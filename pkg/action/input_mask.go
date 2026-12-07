// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package action

import (
	"context"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// WithSensitiveResolvers configures the set of resolver names whose outputs are
// marked sensitive: true or backed by credentials so action input snapshots,
// graph renders, and coercion diagnostics structurally mask them regardless of
// value length or coerced Go type.
func WithSensitiveResolvers(names map[string]bool) ExecutorOption {
	return func(e *Executor) {
		if len(names) == 0 {
			return
		}
		cp := make(map[string]bool, len(names))
		for k, v := range names {
			if v {
				cp[k] = true
			}
		}
		e.sensitiveResolvers = cp
	}
}

// RedactGraphInputs scrubs all materialized action inputs and forEach item
// metadata in graph in place using both structural ValueRef analysis (covering
// sensitive/credential-backed resolvers even when <4 bytes or coerced to
// non-string types) and tracker substring redaction. Intended for render,
// dry-run, and preview commands that inspect graph.Actions without executing.
func RedactGraphInputs(graph *Graph, tracker *redact.Tracker, sensitiveResolvers map[string]bool) {
	if graph == nil || len(graph.Actions) == 0 {
		return
	}
	for _, ea := range graph.Actions {
		if ea == nil {
			continue
		}

		effectiveSensitive, itemTainted := effectiveSensitiveVarsForAction(ea, sensitiveResolvers)

		if ea.ForEachMetadata != nil {
			metaCopy := *ea.ForEachMetadata
			if itemTainted {
				metaCopy.Item = redact.RedactedPlaceholder
			} else {
				var inVR *spec.ValueRef
				if ea.Action != nil && ea.ForEach != nil {
					inVR = ea.ForEach.In
				}
				metaCopy.Item = maskForEachItemBySpec(inVR, metaCopy.Index, metaCopy.Item, sensitiveResolvers)
				if tracker != nil {
					metaCopy.Item = tracker.RedactAny(metaCopy.Item)
				}
			}
			ea.ForEachMetadata = &metaCopy
		}

		if len(ea.MaterializedInputs) == 0 {
			continue
		}
		masked := make(map[string]any, len(ea.MaterializedInputs))
		for k, val := range ea.MaterializedInputs {
			var vr *spec.ValueRef
			if ea.Action != nil && ea.Inputs != nil {
				vr = ea.Inputs[k]
			}
			mVal, _ := maskValueByRef(vr, val, effectiveSensitive, nil, 0)
			if k == "env" && len(ea.WorkflowEnv) > 0 {
				mVal, _ = maskInheritedWorkflowEnv(ea.WorkflowEnv, []*spec.ValueRef{vr}, mVal, effectiveSensitive, nil)
			}
			masked[k] = mVal
		}
		if tracker != nil {
			masked = tracker.RedactMap(masked)
		}
		ea.MaterializedInputs = masked
		ea.StaticWorkflowEnv = nil
		ea.ActionEnvOverride = nil
	}
}

func effectiveSensitiveVarsForAction(ea *ExpandedAction, sensitiveResolvers map[string]bool) (map[string]bool, bool) {
	if ea == nil || ea.Action == nil || ea.ForEach == nil || ea.ForEach.In == nil {
		return sensitiveResolvers, false
	}
	inVR := ea.ForEach.In
	itemTainted := false
	if inVR.Literal != nil {
		if slice, ok := inVR.Literal.([]any); ok && ea.ForEachMetadata != nil &&
			ea.ForEachMetadata.Index >= 0 && ea.ForEachMetadata.Index < len(slice) {
			itemTainted = literalSpecIsTainted(slice[ea.ForEachMetadata.Index], sensitiveResolvers, nil, 0)
		} else {
			itemTainted = literalSpecIsTainted(inVR.Literal, sensitiveResolvers, nil, 0)
		}
	} else {
		itemTainted = valueRefIsSecret(inVR, sensitiveResolvers, nil)
	}
	if !itemTainted {
		return sensitiveResolvers, false
	}
	cp := make(map[string]bool, len(sensitiveResolvers)+2)
	for k, v := range sensitiveResolvers {
		if v {
			cp[k] = true
		}
	}
	cp["__item"] = true
	if ea.ForEach.Item != "" {
		cp[ea.ForEach.Item] = true
	}
	return cp, true
}

func maskForEachItemBySpec(inVR *spec.ValueRef, index int, item any, sensitiveResolvers map[string]bool) any {
	if inVR == nil || inVR.Literal == nil {
		return item
	}
	slice, ok := inVR.Literal.([]any)
	if !ok || index < 0 || index >= len(slice) {
		return item
	}
	masked, _ := maskLiteralBySpec(slice[index], item, sensitiveResolvers, nil, 0)
	return masked
}

// childSecretMask holds per-action sensitive child workflow output keys and
// alias mappings so downstream parent inputs and workflow outputs referencing
// sensitive child outputs are structurally masked regardless of value length or
// Go type.
type childSecretMask struct {
	keysByAction map[string][]string
	aliasMap     map[string]string
}

func (m *childSecretMask) active() bool {
	return m != nil && len(m.keysByAction) > 0
}

// maskResolvedActionInputs builds a copy of resolvedInputs suitable for
// ActionResult.Inputs (and __actions.<name>.inputs) by structurally masking
// inputs derived from scrt:, tkn:, sensitive/credential-backed resolvers, or
// sensitive child workflow outputs before applying tracker.RedactMap. It also
// returns the set of top-level property names carrying secret material so
// provider coercion errors are masked.
func (e *Executor) maskResolvedActionInputs(
	action *ExpandedAction,
	resolvedInputs map[string]any,
	aliasMap map[string]string,
	tracker *redact.Tracker,
) (map[string]any, map[string]bool) {
	if resolvedInputs == nil {
		return nil, nil
	}

	effectiveSensitive, _ := effectiveSensitiveVarsForAction(action, e.sensitiveResolvers)
	var childMask *childSecretMask
	if e.actionContext != nil {
		if sensKeys := e.actionContext.GetSensitiveOutputKeys(); len(sensKeys) > 0 {
			childMask = &childSecretMask{
				keysByAction: sensKeys,
				aliasMap:     aliasMap,
			}
		}
	}
	masked := make(map[string]any, len(resolvedInputs))
	secretProps := make(map[string]bool)

	if action != nil && action.HasCall() {
		def := e.calls[action.Call]
		taintedArgs := make(map[string]bool)
		for argName, argVR := range action.Args {
			if valueRefIsSecretWithChildOutputs(argVR, effectiveSensitive, nil, childMask) {
				taintedArgs[argName] = true
			}
		}
		if def != nil {
			for argName, paramDef := range def.Args {
				if taintedArgs[argName] || paramDef == nil || paramDef.Default == nil {
					continue
				}
				defVR := spec.ValueRef{Literal: paramDef.Default}
				if valueRefIsSecretWithChildOutputs(&defVR, effectiveSensitive, nil, childMask) {
					taintedArgs[argName] = true
				}
			}
		}
		for k, val := range resolvedInputs {
			var defVR, actVR *spec.ValueRef
			if def != nil && def.Inputs != nil {
				defVR = def.Inputs[k]
			}
			if action.Action != nil && action.Inputs != nil {
				actVR = action.Inputs[k]
			}
			mVal, isSec := maskValueByRefWithChild(defVR, val, effectiveSensitive, taintedArgs, childMask, 0)
			if actVR != nil {
				var actSec bool
				mVal, actSec = maskValueByRefWithChild(actVR, mVal, effectiveSensitive, nil, childMask, 0)
				if actSec {
					isSec = true
				}
			}
			if k == "env" && len(action.WorkflowEnv) > 0 {
				var wfSec bool
				mVal, wfSec = maskInheritedWorkflowEnvWithChild(action.WorkflowEnv, []*spec.ValueRef{defVR, actVR}, mVal, effectiveSensitive, nil, childMask)
				if wfSec {
					isSec = true
				}
			}
			masked[k] = mVal
			if isSec {
				secretProps[k] = true
			}
		}
	} else {
		for k, val := range resolvedInputs {
			var vr *spec.ValueRef
			if action != nil && action.Action != nil && action.Inputs != nil {
				vr = action.Inputs[k]
			}
			mVal, isSec := maskValueByRefWithChild(vr, val, effectiveSensitive, nil, childMask, 0)
			if k == "env" && action != nil && len(action.WorkflowEnv) > 0 {
				var wfSec bool
				mVal, wfSec = maskInheritedWorkflowEnvWithChild(action.WorkflowEnv, []*spec.ValueRef{vr}, mVal, effectiveSensitive, nil, childMask)
				if wfSec {
					isSec = true
				}
			}
			masked[k] = mVal
			if isSec {
				secretProps[k] = true
			}
		}
	}

	if tracker != nil {
		masked = tracker.RedactMap(masked)
	}
	return masked, secretProps
}

func maskInheritedWorkflowEnv(
	workflowEnv map[string]*spec.ValueRef,
	overrideVRs []*spec.ValueRef,
	envVal any,
	sensitiveResolvers map[string]bool,
	taintedArgs map[string]bool,
) (any, bool) {
	return maskInheritedWorkflowEnvWithChild(workflowEnv, overrideVRs, envVal, sensitiveResolvers, taintedArgs, nil)
}

func maskInheritedWorkflowEnvWithChild(
	workflowEnv map[string]*spec.ValueRef,
	overrideVRs []*spec.ValueRef,
	envVal any,
	sensitiveResolvers map[string]bool,
	taintedArgs map[string]bool,
	childMask *childSecretMask,
) (any, bool) {
	valMap, ok := envVal.(map[string]any)
	if !ok || len(workflowEnv) == 0 {
		return envVal, false
	}

	overriddenKeys := make(map[string]bool)
	for _, ovr := range overrideVRs {
		if ovr == nil || ovr.Literal == nil {
			continue
		}
		if litMap, isMap := ovr.Literal.(map[string]any); isMap && !spec.IsValueRefMap(litMap) {
			for k := range litMap {
				overriddenKeys[k] = true
			}
		}
	}

	out := make(map[string]any, len(valMap))
	anySecret := false
	for k, elemVal := range valMap {
		wfVR, inWF := workflowEnv[k]
		if !inWF || wfVR == nil || overriddenKeys[k] {
			out[k] = elemVal
			continue
		}
		mElem, isSec := maskValueByRefWithChild(wfVR, elemVal, sensitiveResolvers, taintedArgs, childMask, 1)
		out[k] = mElem
		if isSec {
			anySecret = true
		}
	}
	return out, anySecret
}

func maskValueByRef(
	vr *spec.ValueRef,
	val any,
	sensitiveResolvers map[string]bool,
	taintedArgs map[string]bool,
	depth int,
) (any, bool) {
	return maskValueByRefWithChild(vr, val, sensitiveResolvers, taintedArgs, nil, depth)
}

func maskValueByRefWithChild(
	vr *spec.ValueRef,
	val any,
	sensitiveResolvers map[string]bool,
	taintedArgs map[string]bool,
	childMask *childSecretMask,
	depth int,
) (any, bool) {
	if vr == nil || depth > 32 {
		return val, false
	}

	if vr.Secret != nil || vr.Token != nil {
		return redact.RedactedPlaceholder, true
	}

	if vr.Resolver != nil {
		if bindingIsTainted(*vr.Resolver, sensitiveResolvers, taintedArgs) {
			return redact.RedactedPlaceholder, true
		}
		return val, false
	}

	if vr.Expr != nil || vr.Tmpl != nil {
		if exprOrTmplIsTainted(vr, sensitiveResolvers, taintedArgs) || valueRefTouchesSensitiveChildOutput(vr, childMask) {
			return redact.RedactedPlaceholder, true
		}
		return val, false
	}

	if vr.Literal != nil {
		return maskLiteralBySpecWithChild(vr.Literal, val, sensitiveResolvers, taintedArgs, childMask, depth+1)
	}

	return val, false
}

func maskLiteralBySpec(
	specNode any,
	val any,
	sensitiveResolvers map[string]bool,
	taintedArgs map[string]bool,
	depth int,
) (any, bool) {
	return maskLiteralBySpecWithChild(specNode, val, sensitiveResolvers, taintedArgs, nil, depth)
}

func maskLiteralBySpecWithChild(
	specNode any,
	val any,
	sensitiveResolvers map[string]bool,
	taintedArgs map[string]bool,
	childMask *childSecretMask,
	depth int,
) (any, bool) {
	if depth > 32 || specNode == nil || val == nil {
		return val, false
	}

	switch typedSpec := specNode.(type) {
	case map[string]any:
		if spec.IsValueRefMap(typedSpec) {
			nestedVR, err := spec.ParseNestedValueRef(typedSpec)
			if err != nil {
				return val, false
			}
			return maskValueByRefWithChild(nestedVR, val, sensitiveResolvers, taintedArgs, childMask, depth+1)
		}
		valMap, ok := val.(map[string]any)
		if !ok {
			return val, false
		}
		out := make(map[string]any, len(valMap))
		anySecret := false
		for k, elemVal := range valMap {
			specChild, hasSpec := typedSpec[k]
			if !hasSpec {
				out[k] = elemVal
				continue
			}
			mChild, childSec := maskLiteralBySpecWithChild(specChild, elemVal, sensitiveResolvers, taintedArgs, childMask, depth+1)
			out[k] = mChild
			if childSec {
				anySecret = true
			}
		}
		return out, anySecret

	case []any:
		valSlice, ok := val.([]any)
		if !ok {
			return val, false
		}
		out := make([]any, len(valSlice))
		anySecret := false
		for i, elemVal := range valSlice {
			if i >= len(typedSpec) {
				out[i] = elemVal
				continue
			}
			mChild, childSec := maskLiteralBySpecWithChild(typedSpec[i], elemVal, sensitiveResolvers, taintedArgs, childMask, depth+1)
			out[i] = mChild
			if childSec {
				anySecret = true
			}
		}
		return out, anySecret

	default:
		return val, false
	}
}

func valueRefIsSecret(vr *spec.ValueRef, sensitiveResolvers, taintedArgs map[string]bool) bool {
	return valueRefIsSecretWithChildOutputs(vr, sensitiveResolvers, taintedArgs, nil)
}

func valueRefIsSecretWithChildOutputs(
	vr *spec.ValueRef,
	sensitiveResolvers, taintedArgs map[string]bool,
	childMask *childSecretMask,
) bool {
	if vr == nil {
		return false
	}
	if vr.ContainsCredentialRef() {
		return true
	}
	if vr.Resolver != nil && bindingIsTainted(*vr.Resolver, sensitiveResolvers, taintedArgs) {
		return true
	}
	if (vr.Expr != nil || vr.Tmpl != nil) &&
		(exprOrTmplIsTainted(vr, sensitiveResolvers, taintedArgs) || valueRefTouchesSensitiveChildOutput(vr, childMask)) {
		return true
	}
	if vr.Literal != nil {
		return literalSpecIsTaintedWithChild(vr.Literal, sensitiveResolvers, taintedArgs, childMask, 0)
	}
	return false
}

func literalSpecIsTainted(specNode any, sensitiveResolvers, taintedArgs map[string]bool, depth int) bool {
	return literalSpecIsTaintedWithChild(specNode, sensitiveResolvers, taintedArgs, nil, depth)
}

func literalSpecIsTaintedWithChild(
	specNode any,
	sensitiveResolvers, taintedArgs map[string]bool,
	childMask *childSecretMask,
	depth int,
) bool {
	if depth > 32 || specNode == nil {
		return false
	}
	switch typed := specNode.(type) {
	case map[string]any:
		if spec.IsValueRefMap(typed) {
			nestedVR, err := spec.ParseNestedValueRef(typed)
			if err != nil {
				return false
			}
			return valueRefIsSecretWithChildOutputs(nestedVR, sensitiveResolvers, taintedArgs, childMask)
		}
		for _, elem := range typed {
			if literalSpecIsTaintedWithChild(elem, sensitiveResolvers, taintedArgs, childMask, depth+1) {
				return true
			}
		}
	case []any:
		for _, elem := range typed {
			if literalSpecIsTaintedWithChild(elem, sensitiveResolvers, taintedArgs, childMask, depth+1) {
				return true
			}
		}
	}
	return false
}

func bindingIsTainted(binding string, sensitiveResolvers, taintedArgs map[string]bool) bool {
	if binding == "" {
		return false
	}
	root, rest, hasDot := strings.Cut(binding, ".")
	if root == "_" && hasDot {
		root, rest, hasDot = strings.Cut(rest, ".")
	}
	if root == "args" && hasDot && len(taintedArgs) > 0 {
		argName, _, _ := strings.Cut(rest, ".")
		return taintedArgs[argName]
	}
	return len(sensitiveResolvers) > 0 && sensitiveResolvers[root]
}

func exprOrTmplIsTainted(vr *spec.ValueRef, sensitiveResolvers, taintedArgs map[string]bool) bool {
	if vr == nil {
		return false
	}
	if vr.ContainsCredentialRef() {
		return true
	}
	if len(sensitiveResolvers) > 0 {
		for varName := range vr.ReferencedVariables() {
			if sensitiveResolvers[varName] || varName == "__dynamic_root" || varName == "__dynamic_resolvers" {
				return true
			}
		}
	}
	if len(taintedArgs) == 0 {
		return false
	}
	if vr.Expr != nil {
		for _, prefix := range []string{"args.", "_.args."} {
			if argVars, err := vr.Expr.GetVariablesWithPrefix(context.Background(), prefix); err == nil {
				for _, argName := range argVars {
					rootArg, _, _ := strings.Cut(argName, ".")
					if taintedArgs[rootArg] {
						return true
					}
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
				if after, ok := strings.CutPrefix(p, "args."); ok {
					rootArg, _, _ := strings.Cut(after, ".")
					if taintedArgs[rootArg] {
						return true
					}
				}
			}
		}
	}
	return false
}

// valueRefTouchesSensitiveChildOutput reports whether an expression or template
// ValueRef accesses a sensitive child workflow output from any completed action
// (either directly via a sensitive key, via a synthesized forEach base/alias
// whose expanded iterations contain sensitive child outputs, via dynamic/whole
// __actions access, or by referencing the whole action/results/outputs map
// without narrowing to a specific non-sensitive field).
func valueRefTouchesSensitiveChildOutput(vr *spec.ValueRef, childMask *childSecretMask) bool {
	if vr == nil || !childMask.active() {
		return false
	}
	var text string
	switch {
	case vr.Expr != nil:
		text = string(*vr.Expr)
	case vr.Tmpl != nil:
		text = string(*vr.Tmpl)
	default:
		return false
	}
	if text == "" {
		return false
	}

	// Dynamic or whole-namespace __actions access (e.g. __actions[_.step],
	// toJson(__actions), index .__actions $k) can reach any completed action's
	// sensitive child outputs, so treat it conservatively as sensitive.
	if vr.ReferencesVariable("__dynamic_actions") || vr.ReferencesVariable("__dynamic_root") {
		return true
	}
	if vr.Expr != nil && celHasDynamicOrWholeActionsAccess(text) {
		return true
	}
	if vr.Tmpl != nil && tmplHasDynamicOrWholeActionsAccess(text) {
		return true
	}

	referenced := ExtractOutputActionRefs(vr, childMask.aliasMap)
	if len(referenced) == 0 {
		return false
	}

	for _, actName := range referenced {
		// If actName is the base name of an expanded forEach action whose
		// iterations recorded sensitive child outputs (stored under "actName[i]"),
		// conservatively classify the base/alias reference as sensitive.
		prefix := actName + "["
		for k, iterSens := range childMask.keysByAction {
			if len(iterSens) > 0 && strings.HasPrefix(k, prefix) {
				return true
			}
		}

		sensKeys := childMask.keysByAction[actName]
		if len(sensKeys) == 0 {
			continue
		}
		sensSet := make(map[string]bool, len(sensKeys))
		for _, k := range sensKeys {
			sensSet[k] = true
		}

		aliasesForAct := make([]string, 0, 1)
		for alias, target := range childMask.aliasMap {
			if target == actName {
				aliasesForAct = append(aliasesForAct, alias)
			}
		}
		if textTouchesSensitiveOutputs(text, actName, aliasesForAct, sensSet) {
			return true
		}
	}
	return false
}

// celHasDynamicOrWholeActionsAccess reports whether a CEL expression accesses
// __actions dynamically (e.g. __actions[_.step]) or as a whole map (e.g.
// toJson(__actions)).
func celHasDynamicOrWholeActionsAccess(s string) bool {
	const sentinel = "__actions"
	idx := 0
	quoteChar := byte(0)

	for idx < len(s) {
		ch := s[idx]
		if quoteChar == 0 {
			if ch == '"' || ch == '\'' || ch == '`' {
				quoteChar = ch
				idx++
				continue
			}
		} else {
			if quoteChar != '`' && ch == '\\' && idx+1 < len(s) {
				idx += 2
				continue
			}
			if ch == quoteChar {
				quoteChar = 0
			}
			idx++
			continue
		}

		if !strings.HasPrefix(s[idx:], sentinel) {
			idx++
			continue
		}
		if idx > 0 && isIdentByte(s[idx-1]) {
			idx++
			continue
		}
		end := idx + len(sentinel)
		if end < len(s) && isIdentByte(s[end]) {
			idx = end
			continue
		}

		// Skip optional whitespace between __actions and . or [.
		next := end
		for next < len(s) && (s[next] == ' ' || s[next] == '\t' || s[next] == '\n' || s[next] == '\r') {
			next++
		}
		if next >= len(s) {
			return true
		}
		switch s[next] {
		case '.':
			// Static field access (__actions.foo).
		case '[':
			inner := next + 1
			for inner < len(s) && (s[inner] == ' ' || s[inner] == '\t') {
				inner++
			}
			if inner >= len(s) || (s[inner] != '"' && s[inner] != '\'') {
				return true
			}
		default:
			// Whole-namespace use such as toJson(__actions) or size(__actions).
			return true
		}
		idx = end
	}
	return false
}

// tmplHasDynamicOrWholeActionsAccess reports whether a Go template accesses
// .__actions / $.__actions as a whole map or via a non-literal index key.
func tmplHasDynamicOrWholeActionsAccess(tmpl string) bool {
	refs, err := gotmpl.GetGoTemplateReferences(tmpl, "", "")
	if err != nil {
		return false
	}
	for _, ref := range refs {
		if ref.Scoped {
			continue
		}
		switch ref.Path {
		case ".__actions", "__actions", ".__dynamic_actions", ".__dynamic_root":
			return true
		}
	}
	return false
}

// textTouchesSensitiveOutputs inspects every reference to actName (or its
// aliases) in text and returns true if any occurrence accesses a key in sensSet
// or fails to narrow past results/outputs to a specific non-sensitive key.
func textTouchesSensitiveOutputs(text, actName string, aliases []string, sensSet map[string]bool) bool {
	patterns := []string{
		"__actions." + actName,
		`__actions["` + actName + `"]`,
		`__actions['` + actName + `']`,
		`(index .__actions "` + actName + `")`,
		`(index $.__actions "` + actName + `")`,
	}

	matchedAny := false
	for _, pat := range patterns {
		searchFrom := 0
		for searchFrom < len(text) {
			pos := strings.Index(text[searchFrom:], pat)
			if pos < 0 {
				break
			}
			end := searchFrom + pos + len(pat)
			if strings.HasPrefix(pat, "__actions.") && end < len(text) && isIdentByte(text[end]) {
				searchFrom = end
				continue
			}
			matchedAny = true
			if !actionAccessSuffixIsSafe(text[end:], sensSet) {
				return true
			}
			searchFrom = end
		}
	}

	for _, alias := range aliases {
		searchFrom := 0
		for searchFrom < len(text) {
			pos := strings.Index(text[searchFrom:], alias)
			if pos < 0 {
				break
			}
			absStart := searchFrom + pos
			end := absStart + len(alias)
			if absStart > 0 && (isIdentByte(text[absStart-1]) || text[absStart-1] == '.') {
				searchFrom = end
				continue
			}
			if end < len(text) && isIdentByte(text[end]) {
				searchFrom = end
				continue
			}
			matchedAny = true
			if !actionAccessSuffixIsSafe(text[end:], sensSet) {
				return true
			}
			searchFrom = end
		}
	}

	// If ExtractOutputActionRefs matched actName via an uncommon form (e.g.
	// multi-arg `index .__actions "act" "results" "outputs" "key"`), conservatively
	// treat as sensitive.
	return !matchedAny
}

// actionAccessSuffixIsSafe returns true only when the suffix immediately
// following an action reference narrows to a non-results field, a non-outputs
// results field, or a literal non-sensitive key under .results.outputs.
func actionAccessSuffixIsSafe(suffix string, sensSet map[string]bool) bool {
	if !strings.HasPrefix(suffix, ".") {
		return false
	}
	field := parseIdentifier(suffix[1:])
	if field == "" {
		return false
	}
	if field != "results" {
		return true
	}
	afterResults := suffix[1+len(field):]
	if !strings.HasPrefix(afterResults, ".") {
		return false
	}
	subField := parseIdentifier(afterResults[1:])
	if subField == "" {
		return false
	}
	if subField != "outputs" {
		return true
	}
	afterOutputs := afterResults[1+len(subField):]
	switch {
	case strings.HasPrefix(afterOutputs, "."):
		key := parseIdentifier(afterOutputs[1:])
		return key != "" && !sensSet[key]
	case strings.HasPrefix(afterOutputs, "["):
		key := parseQuotedString(afterOutputs[1:])
		return key != "" && !sensSet[key]
	default:
		return false
	}
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}
