// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"fmt"
	"path"
	"strings"
	"sync"
	"text/template/parse"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/types"
	actionpkg "github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
)

// DynamicPathWarning describes a provider input that uses a dynamic path
// (CEL expression, Go template, or resolver binding) which cannot be
// statically analyzed for file bundling.
type DynamicPathWarning struct {
	// Location describes where in the solution the dynamic path was found
	// (e.g., "resolver 'templatePath'").
	Location string
	// Kind is the type of dynamic reference ("expr", "tmpl", "rslvr").
	Kind string
	// Expression is the dynamic expression value.
	Expression string
}

// DetectDynamicPaths scans a solution for provider inputs that use dynamic
// paths (CEL, Go templates, resolver bindings) in file-related fields.
// These paths cannot be statically analyzed and should be covered by
// bundle.include patterns.
func DetectDynamicPaths(sol *solution.Solution) []DynamicPathWarning {
	if sol == nil {
		return nil
	}

	var warnings []DynamicPathWarning

	// Check resolver inputs
	for name, r := range sol.Spec.Resolvers {
		if r == nil || r.Resolve == nil {
			continue
		}
		for _, ps := range r.Resolve.With {
			switch ps.Provider {
			case "file":
				if w := checkDynamicInput(ps.Inputs, "path", fmt.Sprintf("resolver '%s' (file provider)", name)); w != nil {
					warnings = append(warnings, *w)
				}
			case "solution":
				if w := checkDynamicInput(ps.Inputs, "source", fmt.Sprintf("resolver '%s' (solution provider)", name)); w != nil {
					warnings = append(warnings, *w)
				}
			}
		}

		if r.Transform != nil {
			for _, pt := range r.Transform.With {
				if pt.Provider == "file" {
					if w := checkDynamicInput(pt.Inputs, "path", fmt.Sprintf("resolver '%s' transform (file provider)", name)); w != nil {
						warnings = append(warnings, *w)
					}
				}
			}
		}
	}

	// Check action inputs
	if sol.Spec.Workflow != nil {
		checkActionDynamicPaths(sol.Spec.Workflow.Actions, &warnings)
		checkActionDynamicPaths(sol.Spec.Workflow.Finally, &warnings)
	}

	return warnings
}

// checkActionDynamicPaths checks actions for dynamic file paths.
func checkActionDynamicPaths(actions map[string]*actionpkg.Action, warnings *[]DynamicPathWarning) {
	for name, a := range actions {
		if a == nil {
			continue
		}
		switch a.Provider {
		case "file":
			if w := checkDynamicInput(a.Inputs, "path", fmt.Sprintf("action '%s' (file provider)", name)); w != nil {
				*warnings = append(*warnings, *w)
			}
		case "solution":
			if w := checkDynamicInput(a.Inputs, "source", fmt.Sprintf("action '%s' (solution provider)", name)); w != nil {
				*warnings = append(*warnings, *w)
			}
		}
	}
}

// checkDynamicInput checks if a specific input field uses a dynamic reference.
func checkDynamicInput(inputs map[string]*spec.ValueRef, field, location string) *DynamicPathWarning {
	if inputs == nil {
		return nil
	}
	vr := inputs[field]
	if vr == nil {
		return nil
	}

	if vr.Expr != nil {
		return &DynamicPathWarning{
			Location:   location,
			Kind:       "expr",
			Expression: string(*vr.Expr),
		}
	}
	if vr.Tmpl != nil {
		return &DynamicPathWarning{
			Location:   location,
			Kind:       "tmpl",
			Expression: string(*vr.Tmpl),
		}
	}
	if vr.Resolver != nil {
		return &DynamicPathWarning{
			Location:   location,
			Kind:       "rslvr",
			Expression: *vr.Resolver,
		}
	}
	if vr.Secret != nil {
		return &DynamicPathWarning{
			Location:   location,
			Kind:       "scrt",
			Expression: *vr.Secret,
		}
	}
	if vr.Token != nil {
		return &DynamicPathWarning{
			Location:   location,
			Kind:       "tkn",
			Expression: vr.Token.Handler,
		}
	}

	return nil
}

// UncoveredDynamicPaths filters warnings down to dynamic path expressions whose
// static prefix/suffix or wildcard structure is not matched by any pattern in
// sol.Bundle.Include.
func UncoveredDynamicPaths(sol *solution.Solution, warnings []DynamicPathWarning) []DynamicPathWarning {
	if len(warnings) == 0 {
		return nil
	}
	var includes []string
	if sol != nil {
		includes = sol.Bundle.Include
	}
	if len(includes) == 0 {
		return warnings
	}
	var uncovered []DynamicPathWarning
	for _, w := range warnings {
		if !IsDynamicPathCovered(w, includes) {
			uncovered = append(uncovered, w)
		}
	}
	return uncovered
}

// IsDynamicPathCovered reports whether a conservative glob check indicates that
// at least one pattern in includes covers dw.
func IsDynamicPathCovered(dw DynamicPathWarning, includes []string) bool {
	if len(includes) == 0 {
		return false
	}

	exprSegs, hasStatic := buildDynamicSegmentsFromExpression(dw.Kind, dw.Expression)
	if !hasStatic {
		for _, inc := range includes {
			trimmed := normalizeGlobPattern(inc)
			if trimmed == "**" || trimmed == "**/*" {
				return true
			}
		}
		return false
	}

	for _, inc := range includes {
		normInc := normalizeGlobPattern(inc)
		if normInc == "" {
			continue
		}
		patSegs := splitPatternSegments(normInc)
		if len(patSegs) == 0 {
			continue
		}
		if matchDynamicPatternSegments(patSegs, exprSegs) {
			return true
		}
	}
	return false
}

type dynamicToken struct {
	isDyn bool
	lit   string
}

type segmentAtom struct {
	isDyn bool
	ch    byte
}

var parseOnlyCELEnv = sync.OnceValues(func() (*cel.Env, error) {
	return cel.NewEnv()
})

func buildDynamicSegmentsFromExpression(kind, expression string) ([][]segmentAtom, bool) {
	var (
		tokens []dynamicToken
		ok     bool
	)
	switch kind {
	case "tmpl":
		tokens, ok = tokenizeTemplateDynamicPath(expression)
	case "expr":
		tokens, ok = tokenizeExprDynamicPath(expression)
	default:
		return nil, false
	}
	if !ok {
		return nil, false
	}
	return normalizeDynamicSegments(tokens)
}

func tokenizeTemplateDynamicPath(expression string) ([]dynamicToken, bool) {
	trimmed := strings.TrimSpace(expression)
	if trimmed == "" {
		return nil, false
	}
	tree := parse.New("diag")
	tree.Mode = parse.SkipFuncCheck
	rootTree, err := tree.Parse(trimmed, "", "", make(map[string]*parse.Tree))
	if err != nil {
		return nil, false
	}
	if rootTree == nil || rootTree.Root == nil {
		return nil, false
	}

	tokens := make([]dynamicToken, 0, len(rootTree.Root.Nodes))
	for _, node := range rootTree.Root.Nodes {
		switch n := node.(type) {
		case *parse.TextNode:
			tokens = append(tokens, dynamicToken{lit: string(n.Text)})
		case *parse.ActionNode:
			if n.Pipe != nil && len(n.Pipe.Decl) > 0 {
				return nil, false
			}
			tokens = append(tokens, dynamicToken{isDyn: true})
		case *parse.CommentNode:
			continue
		default:
			// Fail closed on control-flow nodes (if/range/with/block/template) so
			// conditional segments are never treated as unconditional.
			return nil, false
		}
	}
	return tokens, true
}

func tokenizeExprDynamicPath(expr string) ([]dynamicToken, bool) {
	trimmed := strings.TrimSpace(expr)
	if trimmed == "" {
		return nil, false
	}
	env, err := parseOnlyCELEnv()
	if err != nil {
		return nil, false
	}
	parsed, iss := env.Parse(trimmed)
	if iss != nil && iss.Err() != nil {
		return nil, false
	}
	var tokens []dynamicToken
	collectCELConcatTokens(parsed.NativeRep().Expr(), &tokens)
	return tokens, true
}

func collectCELConcatTokens(e ast.Expr, out *[]dynamicToken) {
	if e == nil {
		*out = append(*out, dynamicToken{isDyn: true})
		return
	}
	if e.Kind() == ast.LiteralKind {
		if lit := e.AsLiteral(); lit != nil && lit.Type() == types.StringType {
			if s, ok := lit.Value().(string); ok {
				*out = append(*out, dynamicToken{lit: s})
				return
			}
		}
		*out = append(*out, dynamicToken{isDyn: true})
		return
	}
	if e.Kind() == ast.CallKind {
		call := e.AsCall()
		if call.FunctionName() == operators.Add && !call.IsMemberFunction() {
			args := call.Args()
			if len(args) == 2 {
				collectCELConcatTokens(args[0], out)
				collectCELConcatTokens(args[1], out)
				return
			}
		}
	}
	*out = append(*out, dynamicToken{isDyn: true})
}

func normalizeDynamicSegments(tokens []dynamicToken) ([][]segmentAtom, bool) {
	if len(tokens) == 0 {
		return nil, false
	}

	var (
		segments  [][]segmentAtom
		cur       []segmentAtom
		hasStatic bool
	)
	flushSeg := func() bool {
		if len(cur) == 0 {
			return true
		}
		// Drop redundant "." segments; fail closed on ".." traversal.
		if len(cur) == 1 && !cur[0].isDyn && cur[0].ch == '.' {
			cur = nil
			return true
		}
		if len(cur) == 2 && !cur[0].isDyn && !cur[1].isDyn && cur[0].ch == '.' && cur[1].ch == '.' {
			return false
		}
		segments = append(segments, cur)
		cur = nil
		return true
	}

	for _, tok := range tokens {
		if tok.isDyn {
			if len(cur) == 0 || !cur[len(cur)-1].isDyn {
				cur = append(cur, segmentAtom{isDyn: true})
			}
			continue
		}
		for i := 0; i < len(tok.lit); i++ {
			b := tok.lit[i]
			if b == '/' {
				if !flushSeg() {
					return nil, false
				}
				continue
			}
			if b != '.' && b != ' ' && b != '\t' {
				hasStatic = true
			}
			cur = append(cur, segmentAtom{ch: b})
		}
	}
	if !flushSeg() {
		return nil, false
	}

	if !hasStatic || len(segments) == 0 {
		return nil, false
	}
	return segments, true
}

func splitPatternSegments(pattern string) []string {
	raw := strings.Split(pattern, "/")
	segs := make([]string, 0, len(raw))
	for _, s := range raw {
		if s == "" || s == "." {
			continue
		}
		segs = append(segs, s)
	}
	return segs
}

func normalizeGlobPattern(pattern string) string {
	p := strings.TrimSpace(pattern)
	p = strings.TrimPrefix(p, "./")
	return p
}

func lastDynamicAtomIndex(atoms []segmentAtom) int {
	for i := len(atoms) - 1; i >= 0; i-- {
		if atoms[i].isDyn {
			return i
		}
	}
	return -1
}

func matchDynamicPatternSegments(patSegs []string, exprSegs [][]segmentAtom) bool {
	if len(patSegs) == 0 && len(exprSegs) == 0 {
		return true
	}
	if len(patSegs) > 0 && patSegs[0] == "**" {
		if matchDynamicPatternSegments(patSegs[1:], exprSegs) {
			return true
		}
		if len(exprSegs) > 0 {
			if matchDynamicPatternSegments(patSegs, exprSegs[1:]) {
				return true
			}
			// Dynamic spans are not proven separator-free (e.g. env="team/dev"),
			// so only a '**' ancestor can absorb nested directory portions while a
			// leading '*' in the next pattern segment matches the post-slash tail.
			if len(patSegs) > 1 {
				if lastDyn := lastDynamicAtomIndex(exprSegs[0]); lastDyn >= 0 {
					tail := exprSegs[0][lastDyn:]
					if matchConservativeSegment(patSegs[1], tail, true) && matchDynamicPatternSegments(patSegs[2:], exprSegs[1:]) {
						return true
					}
				}
			}
		}
		return false
	}
	if len(patSegs) == 0 || len(exprSegs) == 0 {
		return false
	}
	if !matchConservativeSegment(patSegs[0], exprSegs[0], false) {
		return false
	}
	return matchDynamicPatternSegments(patSegs[1:], exprSegs[1:])
}

type globTokenKind uint8

const (
	globLiteral globTokenKind = iota
	globStar
	globAnyChar
	globClass
)

type globToken struct {
	kind globTokenKind
	ch   byte
	raw  string
}

func parseGlobSegmentTokens(pattern string) ([]globToken, bool) {
	var tokens []globToken
	for i := 0; i < len(pattern); i++ {
		switch pattern[i] {
		case '*':
			if len(tokens) == 0 || tokens[len(tokens)-1].kind != globStar {
				tokens = append(tokens, globToken{kind: globStar})
			}
		case '?':
			tokens = append(tokens, globToken{kind: globAnyChar})
		case '[':
			end := i + 1
			if end < len(pattern) && (pattern[end] == '!' || pattern[end] == '^') {
				end++
			}
			if end < len(pattern) && pattern[end] == ']' {
				end++
			}
			for end < len(pattern) && pattern[end] != ']' {
				if pattern[end] == '\\' && end+1 < len(pattern) {
					end++
				}
				end++
			}
			if end >= len(pattern) {
				return nil, false
			}
			tokens = append(tokens, globToken{kind: globClass, raw: pattern[i : end+1]})
			i = end
		case '\\':
			if i+1 >= len(pattern) {
				return nil, false
			}
			i++
			tokens = append(tokens, globToken{kind: globLiteral, ch: pattern[i]})
		default:
			tokens = append(tokens, globToken{kind: globLiteral, ch: pattern[i]})
		}
	}
	return tokens, true
}

func matchConservativeSegment(patSeg string, atoms []segmentAtom, allowLeadingDyn bool) bool {
	globTokens, ok := parseGlobSegmentTokens(patSeg)
	if !ok {
		return false
	}

	type state struct{ pi, ai int }
	memo := make(map[state]bool)
	var match func(pi, ai int) bool
	match = func(pi, ai int) bool {
		st := state{pi: pi, ai: ai}
		if v, seen := memo[st]; seen {
			return v
		}

		res := false
		switch {
		case pi == len(globTokens) && ai == len(atoms):
			res = true
		case ai < len(atoms) && atoms[ai].isDyn:
			// Dynamic spans can expand across path separators unless proven
			// separator-free, so only a leading '*' directly under '**' covers them.
			if allowLeadingDyn && pi == 0 && ai == 0 && globTokens[pi].kind == globStar {
				res = match(pi, ai+1)
			}
		case pi < len(globTokens) && globTokens[pi].kind == globStar:
			if match(pi+1, ai) {
				res = true
			} else if ai < len(atoms) && match(pi, ai+1) {
				res = true
			}
		case pi == len(globTokens) || ai == len(atoms):
			res = false
		default:
			gt := globTokens[pi]
			switch gt.kind {
			case globStar:
				// Handled above before consuming literal atoms.
				res = false
			case globLiteral:
				res = gt.ch == atoms[ai].ch && match(pi+1, ai+1)
			case globAnyChar:
				res = match(pi+1, ai+1)
			case globClass:
				matched, err := path.Match(gt.raw, string([]byte{atoms[ai].ch}))
				res = err == nil && matched && match(pi+1, ai+1)
			}
		}

		memo[st] = res
		return res
	}

	return match(0, 0)
}
