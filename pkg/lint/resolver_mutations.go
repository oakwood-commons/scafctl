// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"encoding/json"
	"fmt"
	"maps"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

const (
	ruleWriteOperationInResolver = "write-operation-in-resolver"
	ruleHTTPMutatingInResolver   = "http-mutating-in-resolver"
	httpProviderName             = "http"
)

type graphqlOperationKind int

const (
	graphqlKindNone graphqlOperationKind = iota
	graphqlKindQuery
	graphqlKindMutation
	graphqlKindSubscription
)

// lintResolverMutations checks resolver steps (resolve, transform, validate) for
// write operations on providers with loaded descriptors and for mutating HTTP
// requests that would cause external side effects during --dry-run, render, or
// validate resolver.
func lintResolverMutations(sol *solution.Solution, result *Result, registry providerLookup) {
	if sol == nil || len(sol.Spec.Resolvers) == 0 {
		return
	}

	for _, resolverName := range sortedResolverKeys(sol.Spec.Resolvers) {
		res := sol.Spec.Resolvers[resolverName]
		if res == nil {
			continue
		}
		baseLoc := fmt.Sprintf("resolvers.%s", resolverName)

		if res.Resolve != nil {
			for i, step := range res.Resolve.With {
				stepLoc := fmt.Sprintf("%s.resolve.with[%d]", baseLoc, i)
				lintResolverStepMutations(sol, resolverName, stepLoc, step.Provider, step.Call, step.Inputs, step.Args, result, registry)
			}
		}
		if res.Transform != nil {
			for i, step := range res.Transform.With {
				stepLoc := fmt.Sprintf("%s.transform.with[%d]", baseLoc, i)
				lintResolverStepMutations(sol, resolverName, stepLoc, step.Provider, step.Call, step.Inputs, step.Args, result, registry)
			}
		}
		if res.Validate != nil {
			for i, step := range res.Validate.With {
				stepLoc := fmt.Sprintf("%s.validate.with[%d]", baseLoc, i)
				lintResolverStepMutations(sol, resolverName, stepLoc, step.Provider, step.Call, step.Inputs, step.Args, result, registry)
			}
		}
	}
}

func lintResolverStepMutations(
	sol *solution.Solution,
	resolverName, stepLoc, providerName, callName string,
	inputs, args map[string]*spec.ValueRef,
	result *Result,
	registry providerLookup,
) {
	if providerName != "" && callName == "" {
		lintWriteOperationStep(sol, resolverName, stepLoc, providerName, inputs, result, registry)
		if providerName == httpProviderName {
			lintHTTPMutatingDirectStep(sol, resolverName, stepLoc, inputs, result)
		}
		return
	}

	if providerName == "" && callName != "" && sol.Spec.Calls != nil {
		def := sol.Spec.Calls[callName]
		if def == nil || def.Provider == "" {
			return
		}
		boundInputs := bindCallInputsForLint(def, args)
		lintWriteOperationForInputs(resolverName, stepLoc, def.Provider, boundInputs, result, registry)
		if def.Provider == httpProviderName {
			lintHTTPMutatingStep(resolverName, stepLoc, boundInputs, result)
		}
	}
}

func lintWriteOperationStep(
	sol *solution.Solution,
	resolverName, stepLoc, providerName string,
	inputs map[string]*spec.ValueRef,
	result *Result,
	registry providerLookup,
) {
	if inputs == nil {
		// bundler.MergePluginDefaults skips nil resolver input maps, so plugin
		// defaults are never applied to steps that omit inputs.
		return
	}
	if _, hasOp := inputs["operation"]; hasOp {
		lintWriteOperationForInputs(resolverName, stepLoc+".inputs.operation", providerName, inputs, result, registry)
		return
	}
	if defaults := providerPluginDefaults(sol, providerName); len(defaults) > 0 {
		lintWriteOperationForInputs(resolverName, stepLoc, providerName, defaults, result, registry)
	}
}

func lintWriteOperationForInputs(
	resolverName, findingLoc, providerName string,
	inputs map[string]*spec.ValueRef,
	result *Result,
	registry providerLookup,
) {
	if registry == nil || inputs == nil || providerName == "" {
		return
	}
	p, ok := registry.Get(providerName)
	if !ok || p == nil {
		return
	}
	desc := p.Descriptor()
	if desc == nil {
		return
	}
	opRef := inputs["operation"]
	if opRef == nil || opRef.Literal == nil {
		return
	}
	op, ok := opRef.Literal.(string)
	if !ok || op == "" {
		return
	}
	if !desc.IsWriteOperation(op) {
		return
	}
	result.addFinding(
		SeverityError,
		"provider",
		findingLoc,
		fmt.Sprintf("resolver '%s' uses write operation %q on provider %q; resolvers execute during --dry-run, render, and validate resolver", resolverName, op, providerName),
		"Move mutating operations to spec.workflow.actions so --dry-run skips external side effects",
		ruleWriteOperationInResolver,
	)
}

func providerPluginDefaults(sol *solution.Solution, providerName string) map[string]*spec.ValueRef {
	if sol == nil || providerName == "" {
		return nil
	}
	var defaults map[string]*spec.ValueRef
	for _, p := range sol.Bundle.Plugins {
		if (p.Kind == "" || p.Kind == solution.PluginKindProvider) && p.LocalName() == providerName && len(p.Defaults) > 0 {
			defaults = p.Defaults
		}
	}
	return defaults
}

func lintHTTPMutatingDirectStep(
	sol *solution.Solution,
	resolverName, stepLoc string,
	inputs map[string]*spec.ValueRef,
	result *Result,
) {
	if inputs == nil {
		// bundler.MergePluginDefaults skips nil resolver input maps, so plugin
		// defaults are never applied to steps that omit inputs.
		return
	}
	findingLoc := stepLoc + ".inputs.method"
	effectiveInputs := inputs
	if defaults := providerPluginDefaults(sol, httpProviderName); len(defaults) > 0 {
		if _, hasInlineMethod := inputs["method"]; !hasInlineMethod {
			if _, hasDefaultMethod := defaults["method"]; hasDefaultMethod {
				findingLoc = stepLoc
			}
		}
		merged := make(map[string]*spec.ValueRef, len(defaults)+len(inputs))
		maps.Copy(merged, defaults)
		maps.Copy(merged, inputs)
		effectiveInputs = merged
	}
	lintHTTPMutatingStep(resolverName, findingLoc, effectiveInputs, result)
}

func lintHTTPMutatingStep(
	resolverName, findingLoc string,
	inputs map[string]*spec.ValueRef,
	result *Result,
) {
	if inputs == nil {
		return
	}
	methodRef := inputs["method"]
	if methodRef == nil || methodRef.Literal == nil {
		return
	}
	rawMethod, ok := methodRef.Literal.(string)
	if !ok {
		return
	}
	method := strings.ToUpper(strings.TrimSpace(rawMethod))

	switch method {
	case "PUT", "PATCH", "DELETE":
		result.addFinding(
			SeverityWarning,
			"provider",
			findingLoc,
			fmt.Sprintf("resolver '%s' sends HTTP %s request via provider \"http\"; resolvers execute during --dry-run, render, and validate resolver", resolverName, method),
			"Move mutating HTTP requests to spec.workflow.actions, or add '# scafctl-lint-ignore: http-mutating-in-resolver' if this endpoint is intentionally read-only",
			ruleHTTPMutatingInResolver,
		)
	case "POST":
		switch classifyHTTPPostGraphQL(inputs) {
		case graphqlKindQuery:
			return
		case graphqlKindMutation:
			result.addFinding(
				SeverityWarning,
				"provider",
				findingLoc,
				fmt.Sprintf("resolver '%s' sends a GraphQL mutation over HTTP POST; resolvers execute during --dry-run, render, and validate resolver", resolverName),
				"Move GraphQL mutations to spec.workflow.actions so --dry-run skips external side effects",
				ruleHTTPMutatingInResolver,
			)
		case graphqlKindSubscription, graphqlKindNone:
			result.addFinding(
				SeverityWarning,
				"provider",
				findingLoc,
				fmt.Sprintf("resolver '%s' sends HTTP POST request via provider \"http\"; resolvers execute during --dry-run, render, and validate resolver", resolverName),
				"Move mutating HTTP requests to spec.workflow.actions, or add '# scafctl-lint-ignore: http-mutating-in-resolver' if this endpoint is intentionally read-only",
				ruleHTTPMutatingInResolver,
			)
		}
	}
}

func classifyHTTPPostGraphQL(inputs map[string]*spec.ValueRef) graphqlOperationKind {
	if bt, hasBT := paginationBodyTemplate(inputs["pagination"]); hasBT {
		return classifyHTTPBodyTemplate(bt)
	}
	return classifyHTTPBodyRef(inputs["body"])
}

func classifyHTTPBodyRef(bodyRef *spec.ValueRef) graphqlOperationKind {
	if bodyRef == nil {
		return graphqlKindNone
	}
	if s, ok := bodyRef.Literal.(string); ok {
		return classifyHTTPBodyString(s)
	}
	if bodyRef.Tmpl != nil {
		return classifyHTTPBodyString(string(*bodyRef.Tmpl))
	}
	if m, ok := bodyRef.Literal.(map[string]any); ok {
		return classifyHTTPBodyMap(m)
	}
	return graphqlKindNone
}

func paginationBodyTemplate(pagRef *spec.ValueRef) (string, bool) {
	if pagRef == nil {
		return "", false
	}
	pm, ok := pagRef.Literal.(map[string]any)
	if !ok {
		return "", false
	}
	rawBT, exists := pm["bodyTemplate"]
	if !exists || rawBT == nil {
		return "", false
	}
	bt, ok := rawBT.(string)
	if !ok {
		return "", true
	}
	if strings.TrimSpace(bt) == "" {
		return "", false
	}
	return bt, true
}

func classifyHTTPBodyMap(m map[string]any) graphqlOperationKind {
	q, exists := m["query"]
	if !exists || q == nil {
		return graphqlKindNone
	}
	switch v := q.(type) {
	case string:
		return classifyGraphQLDocument(v, false)
	case map[string]any:
		if tmpl, ok := v["tmpl"].(string); ok {
			return classifyGraphQLDocument(tmpl, false)
		}
	}
	return graphqlKindNone
}

func classifyHTTPBodyString(raw string) graphqlOperationKind {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return graphqlKindNone
	}
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
			return classifyHTTPBodyMap(obj)
		}
		if kind := classifyTopLevelJSONQueryFields(trimmed, false); kind != graphqlKindNone {
			return kind
		}
	}
	return classifyGraphQLDocument(trimmed, false)
}

func classifyHTTPBodyTemplate(bt string) graphqlOperationKind {
	trimmed := strings.TrimSpace(bt)
	if trimmed == "" {
		return graphqlKindNone
	}
	if kind := classifyTopLevelJSONQueryFields(trimmed, true); kind != graphqlKindNone {
		return kind
	}
	unquoted := strings.TrimLeft(trimmed, "'\"")
	if strings.HasPrefix(unquoted, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(unquoted), &obj); err == nil {
			return classifyHTTPBodyMap(obj)
		}
	}
	return graphqlKindNone
}

// classifyTopLevelJSONQueryFields scans an incomplete or templated JSON object
// (including conditional template branches) for top-level "query" string fields
// without matching nested keys (such as variables.query). Every JSON object
// and conditional branch in a template must classify as GraphQL; any mutation
// or subscription across branches escalates the overall kind accordingly.
func classifyTopLevelJSONQueryFields(s string, allowTruncated bool) graphqlOperationKind {
	var hasQuery, hasMutation, hasSubscription bool
	depth := 0
	inObj := false
	sawQueryInObj := false
	needsBranchQuery := false

	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '?', ':':
			if depth == 0 {
				needsBranchQuery = true
			}
		case '{':
			if depth == 0 {
				isTemplateTag := i+1 < len(s) && s[i+1] == '{'
				inObj = !isTemplateTag
				sawQueryInObj = false
			}
			depth++
		case '[':
			if depth > 0 {
				depth++
			}
		case '}', ']':
			if depth > 0 {
				depth--
				if depth == 0 {
					if inObj && !sawQueryInObj {
						return graphqlKindNone
					}
					inObj = false
				}
			}
		case '"':
			if depth == 0 {
				continue
			}
			rawToken, endIdx, terminated := scanJSONStringToken(s, i)
			if !terminated {
				if !hasQuery && !hasMutation && !hasSubscription {
					return graphqlKindNone
				}
				return combineGraphQLKinds(hasQuery, hasMutation, hasSubscription)
			}
			i = endIdx
			if depth != 1 || !inObj || decodeJSONStringToken(rawToken) != "query" {
				continue
			}
			j := skipJSONWhitespace(s, endIdx+1)
			if j >= len(s) || s[j] != ':' {
				continue
			}
			j = skipJSONWhitespace(s, j+1)
			if j >= len(s) || s[j] != '"' {
				continue
			}
			valToken, valEndIdx, _ := scanJSONStringToken(s, j)
			i = valEndIdx
			sawQueryInObj = true
			needsBranchQuery = false
			switch classifyGraphQLDocument(decodeJSONStringToken(valToken), allowTruncated) {
			case graphqlKindMutation:
				hasMutation = true
			case graphqlKindSubscription:
				hasSubscription = true
			case graphqlKindQuery:
				hasQuery = true
			case graphqlKindNone:
				return graphqlKindNone
			}
		}
	}

	if needsBranchQuery {
		return graphqlKindNone
	}
	return combineGraphQLKinds(hasQuery, hasMutation, hasSubscription)
}

func combineGraphQLKinds(hasQuery, hasMutation, hasSubscription bool) graphqlOperationKind {
	if hasMutation {
		return graphqlKindMutation
	}
	if hasSubscription {
		return graphqlKindSubscription
	}
	if hasQuery {
		return graphqlKindQuery
	}
	return graphqlKindNone
}

func scanJSONStringToken(s string, openQuoteIdx int) (content string, closeQuoteIdx int, terminated bool) {
	escaped := false
	for i := openQuoteIdx + 1; i < len(s); i++ {
		b := s[i]
		if escaped {
			escaped = false
			continue
		}
		if b == '\\' {
			escaped = true
			continue
		}
		if b == '"' {
			return s[openQuoteIdx+1 : i], i, true
		}
	}
	return s[openQuoteIdx+1:], len(s) - 1, false
}

func decodeJSONStringToken(raw string) string {
	var unescaped string
	if err := json.Unmarshal([]byte(`"`+raw+`"`), &unescaped); err == nil {
		return unescaped
	}
	return raw
}

func skipJSONWhitespace(s string, i int) int {
	for i < len(s) {
		switch s[i] {
		case ' ', '\t', '\r', '\n':
			i++
		default:
			return i
		}
	}
	return i
}

// classifyGraphQLDocument inspects all top-level definitions in a GraphQL
// executable document. It returns graphqlKindMutation if any mutation appears,
// graphqlKindSubscription if any subscription appears, graphqlKindQuery if only
// queries/fragments appear, or graphqlKindNone otherwise.
func classifyGraphQLDocument(doc string, allowTruncated bool) graphqlOperationKind {
	rest := skipGraphQLTrivia(doc)
	if rest == "" {
		return graphqlKindNone
	}

	var hasQuery, hasMutation, hasSubscription, sawOp bool
	for rest != "" {
		rest = skipGraphQLTrivia(rest)
		if rest == "" {
			break
		}

		if hasGraphQLFragmentKeyword(rest) {
			after, ok := skipGraphQLBraceBlock(rest[len("fragment"):])
			if !ok {
				if allowTruncated {
					break
				}
				return graphqlKindNone
			}
			rest = after
			continue
		}

		matchedOp := false
		for _, kw := range []struct {
			word string
			kind graphqlOperationKind
		}{
			{word: "mutation", kind: graphqlKindMutation},
			{word: "subscription", kind: graphqlKindSubscription},
			{word: "query", kind: graphqlKindQuery},
		} {
			if !hasGraphQLOperationKeyword(rest, kw.word) {
				continue
			}
			matchedOp = true
			sawOp = true
			switch kw.kind {
			case graphqlKindMutation:
				hasMutation = true
			case graphqlKindSubscription:
				hasSubscription = true
			case graphqlKindQuery:
				hasQuery = true
			case graphqlKindNone:
			}
			after, ok := skipGraphQLBraceBlock(rest[len(kw.word):])
			if !ok {
				if allowTruncated {
					rest = ""
					break
				}
				return graphqlKindNone
			}
			rest = after
			break
		}
		if matchedOp {
			continue
		}

		if !sawOp && rest[0] == '{' {
			afterBrace := skipGraphQLTrivia(rest[1:])
			if afterBrace != "" && (isGraphQLNameStart(afterBrace[0]) || strings.HasPrefix(afterBrace, "...")) {
				hasQuery = true
				sawOp = true
				after, ok := skipGraphQLBraceBlock(rest)
				if !ok {
					if allowTruncated {
						break
					}
					return graphqlKindNone
				}
				rest = after
				continue
			}
		}

		return graphqlKindNone
	}

	if hasMutation {
		return graphqlKindMutation
	}
	if hasSubscription {
		return graphqlKindSubscription
	}
	if hasQuery {
		return graphqlKindQuery
	}
	return graphqlKindNone
}

func hasGraphQLFragmentKeyword(s string) bool {
	if !strings.HasPrefix(s, "fragment") {
		return false
	}
	return len(s) > len("fragment") && isGraphQLTriviaByte(s[len("fragment")])
}

func hasGraphQLOperationKeyword(s, keyword string) bool {
	if !strings.HasPrefix(s, keyword) {
		return false
	}
	tail := s[len(keyword):]
	if tail == "" {
		return false
	}
	switch tail[0] {
	case ' ', '\t', '\r', '\n', ',', '#', '{', '(', '@':
		return strings.ContainsRune(tail, '{')
	default:
		return false
	}
}

func skipGraphQLTrivia(s string) string {
	s = strings.TrimPrefix(s, "\uFEFF")
	for len(s) > 0 {
		switch {
		case isGraphQLTriviaByte(s[0]):
			s = s[1:]
		case s[0] == '#':
			idx := strings.IndexByte(s, '\n')
			if idx < 0 {
				return ""
			}
			s = s[idx+1:]
		default:
			return s
		}
	}
	return ""
}

func isGraphQLTriviaByte(b byte) bool {
	return b == ' ' || b == '\t' || b == '\r' || b == '\n' || b == ','
}

func isGraphQLNameStart(b byte) bool {
	return (b >= 'A' && b <= 'Z') || (b >= 'a' && b <= 'z') || b == '_'
}

func skipGraphQLBraceBlock(s string) (string, bool) {
	depth := 0
	parenDepth := 0
	inString := false
	inBlockString := false
	inComment := false
	escaped := false

	for i := 0; i < len(s); i++ {
		b := s[i]
		if inComment {
			if b == '\n' {
				inComment = false
			}
			continue
		}
		if inBlockString {
			if b == '\\' && i+3 < len(s) && s[i+1] == '"' && s[i+2] == '"' && s[i+3] == '"' {
				i += 3
				continue
			}
			if b == '"' && i+2 < len(s) && s[i+1] == '"' && s[i+2] == '"' {
				inBlockString = false
				i += 2
			}
			continue
		}
		if inString {
			if escaped {
				escaped = false
				continue
			}
			if b == '\\' {
				escaped = true
				continue
			}
			if b == '"' {
				inString = false
			}
			continue
		}
		switch b {
		case '#':
			inComment = true
		case '"':
			if i+2 < len(s) && s[i+1] == '"' && s[i+2] == '"' {
				inBlockString = true
				i += 2
			} else {
				inString = true
			}
		case '(':
			if depth == 0 {
				parenDepth++
			}
		case ')':
			if depth == 0 && parenDepth > 0 {
				parenDepth--
			}
		case '{':
			if parenDepth == 0 {
				depth++
			}
		case '}':
			if parenDepth == 0 && depth > 0 {
				depth--
				if depth == 0 {
					return s[i+1:], true
				}
			}
		}
	}
	return "", false
}
