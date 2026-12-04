// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"bytes"
	"fmt"
	"math"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/refactor"
	"github.com/oakwood-commons/scafctl/pkg/refindex"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/sourcepos"
	"gopkg.in/yaml.v3"
)

const (
	preferParameterDefaultRule = "prefer-parameter-default"
	staticProviderName         = "static"
	staticValueInput           = "value"
	maxFixLineColumn           = 1 << 30
)

// compareFixLocations defines a strict weak ordering over finding locations that
// orders bracketed sequence indices descending (so removing a higher-index element
// never shifts an earlier index in the same sequence) and compares all other path
// segments lexicographically.
func compareFixLocations(a, b string) bool {
	ia, ib := 0, 0
	for ia < len(a) && ib < len(b) {
		if a[ia] == '[' && b[ib] == '[' {
			idxA, nextA, okA := parseBracketIndexAt(a, ia)
			idxB, nextB, okB := parseBracketIndexAt(b, ib)
			if okA != okB {
				return okA
			}
			if okA {
				if idxA != idxB {
					return idxA > idxB
				}
				ia = nextA
				ib = nextB
				continue
			}
		}
		if a[ia] != b[ib] {
			return a[ia] < b[ib]
		}
		ia++
		ib++
	}
	return len(a) < len(b)
}

func parseBracketIndexAt(s string, open int) (idx, next int, ok bool) {
	if open < 0 || open >= len(s) || s[open] != '[' {
		return 0, 0, false
	}
	closeRel := strings.IndexByte(s[open+1:], ']')
	if closeRel <= 0 {
		return 0, 0, false
	}
	end := open + 1 + closeRel
	for i := open + 1; i < end; i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, 0, false
		}
	}
	n, err := strconv.Atoi(s[open+1 : end])
	if err != nil {
		return 0, 0, false
	}
	return n, end + 1, true
}

func splitIndexedLocation(loc string) (prefix string, idx int, ok bool) {
	if !strings.HasSuffix(loc, "]") {
		return "", 0, false
	}
	open := strings.LastIndexByte(loc, '[')
	if open <= 0 {
		return "", 0, false
	}
	n, next, ok := parseBracketIndexAt(loc, open)
	if !ok || next != len(loc) {
		return "", 0, false
	}
	return loc[:open], n, true
}

// lintPreferParameterDefault warns when a resolver pairs an unconditional
// single-key/alias 'parameter' source (without 'default' or 'type: fetch')
// immediately with an unconditional literal 'static' source. Because
// 'inputs.default' applies only when the parameter is omitted, migrating from a
// separate 'static' fallback intentionally surfaces invalid supplied CLI values
// (such as coercion or 'file://' read errors) rather than masking them; authors
// who want fallback recovery on invalid supplied values can gate fallthrough
// with an explicit 'continueOnError' condition or suppress the warning.
func lintPreferParameterDefault(sol *solution.Solution, result *Result) {
	if sol == nil || len(sol.Spec.Resolvers) == 0 {
		return
	}

	for _, name := range sortedResolverKeys(sol.Spec.Resolvers) {
		res := sol.Spec.Resolvers[name]
		if res == nil || res.Resolve == nil || len(res.Resolve.With) < 2 {
			continue
		}

		for i := 0; i < len(res.Resolve.With)-1; i++ {
			if !isPreferParameterDefaultPair(res, i) {
				continue
			}
			location := fmt.Sprintf("resolvers.%s.resolve.with[%d]", name, i)
			result.addFinding(
				SeverityWarning,
				"best-practice",
				location,
				fmt.Sprintf("resolver '%s' pairs 'parameter' at resolve.with[%d] with a literal 'static' fallback at resolve.with[%d]; set 'default' directly on the parameter source instead", name, i, i+1),
				"Move the static literal 'inputs.value' into 'inputs.default' on the parameter source and remove the redundant 'static' step (or run 'validate --fix')",
				preferParameterDefaultRule,
			)
		}
	}
}

func isPreferParameterDefaultPair(res *resolver.Resolver, i int) bool {
	if res == nil || res.Resolve == nil || res.Resolve.Until != nil {
		return false
	}
	if i < 0 || i+1 >= len(res.Resolve.With) {
		return false
	}

	step := res.Resolve.With[i]
	if step.Provider != parameterProviderName || step.Call != "" || step.When != nil || step.ForEach != nil {
		return false
	}
	if step.Inputs == nil {
		return false
	}
	if _, hasDefault := step.Inputs[parameterDefaultInput]; hasDefault {
		return false
	}
	if inspect.ParameterStepIsMapMode(step) {
		return false
	}
	if allRef, hasAll := step.Inputs["all"]; hasAll && allRef != nil {
		if !inspect.IsLiteralValueRef(allRef) {
			return false
		}
		if b, isBool := allRef.Literal.(bool); !isBool || b {
			return false
		}
	}
	if _, hasAs := step.Inputs["as"]; hasAs {
		return false
	}
	if !parameterStepHasTargetKey(step) {
		return false
	}
	if !inspect.StepAllowsGuaranteedFallthrough(step) {
		return false
	}

	next := res.Resolve.With[i+1]
	if next.Provider != staticProviderName || next.Call != "" || next.When != nil || next.ForEach != nil {
		return false
	}
	if len(next.Inputs) != 1 {
		return false
	}
	valRef, hasVal := next.Inputs[staticValueInput]
	if !hasVal || !inspect.IsLiteralValueRef(valRef) {
		return false
	}

	return parameterTypeAcceptsLiteralDefault(step, valRef.Literal)
}

func parameterStepHasTargetKey(step resolver.ProviderSource) bool {
	if step.Inputs == nil {
		return false
	}
	if keyRef, ok := step.Inputs["key"]; ok && keyRef != nil {
		if !inspect.IsLiteralValueRef(keyRef) {
			return false
		}
		if s, isStr := keyRef.Literal.(string); isStr && strings.TrimSpace(s) != "" {
			return true
		}
		return false
	}
	if keysRef, ok := step.Inputs["keys"]; ok && keysRef != nil {
		if !inspect.IsLiteralValueRef(keysRef) {
			return false
		}
		switch list := keysRef.Literal.(type) {
		case []any:
			if len(list) == 0 {
				return false
			}
			for _, item := range list {
				s, isStr := item.(string)
				if !isStr || strings.TrimSpace(s) == "" {
					return false
				}
			}
			return true
		case []string:
			if len(list) == 0 {
				return false
			}
			for _, s := range list {
				if strings.TrimSpace(s) == "" {
					return false
				}
			}
			return true
		}
	}
	return false
}

// parameterTypeAcceptsLiteralDefault checks that step's optional 'type' input is
// neither dynamic nor 'fetch', and that any explicit coercion on 'parameter'
// preserves both the runtime kind and exact value of val compared to the
// 'static' provider's literal output when the parameter is omitted.
func parameterTypeAcceptsLiteralDefault(step resolver.ProviderSource, val any) bool {
	typeRef, hasType := step.Inputs[parameterTypeInput]
	if !hasType {
		return true
	}
	if typeRef == nil || !inspect.IsLiteralValueRef(typeRef) {
		return false
	}
	typeStr, isStr := typeRef.Literal.(string)
	if !isStr {
		return false
	}
	switch typeStr {
	case parameterAutoType, "raw":
		return true
	case "fetch":
		return false
	case "string":
		s, ok := val.(string)
		if !ok {
			return false
		}
		return len(s) < 2 || s[0] != '"' || s[len(s)-1] != '"'
	case "int":
		return isSignedIntLiteral(val)
	case "float":
		return isFiniteFloatLiteral(val)
	case "bool":
		_, ok := val.(bool)
		return ok
	case "json":
		_, valIsStr := val.(string)
		return !valIsStr
	case "csv":
		switch val.(type) {
		case []any, []string:
			return true
		default:
			return false
		}
	default:
		return false
	}
}

func isSignedIntLiteral(val any) bool {
	switch val.(type) {
	case int, int8, int16, int32, int64:
		return true
	default:
		return false
	}
}

func isFiniteFloatLiteral(val any) bool {
	switch v := val.(type) {
	case float32:
		f := float64(v)
		return !math.IsInf(f, 0) && !math.IsNaN(f)
	case float64:
		return !math.IsInf(v, 0) && !math.IsNaN(v)
	default:
		return false
	}
}

func quickFixPreferParameterDefault(sol *solution.Solution, f *Finding) ([]refactor.TextEdit, bool) {
	edits, _, err := computePreferParameterDefaultEdits(sol, f)
	if err != nil || len(edits) == 0 {
		return nil, false
	}
	return edits, true
}

func fixPreferParameterDefault(sol *solution.Solution, f *Finding) (*Fix, error) {
	edits, detail, err := computePreferParameterDefaultEdits(sol, f)
	if err != nil {
		return nil, err
	}
	if len(edits) == 0 {
		return &Fix{}, nil
	}
	return &Fix{
		Edits:  edits,
		Detail: detail,
	}, nil
}

func computePreferParameterDefaultEdits(sol *solution.Solution, f *Finding) ([]refactor.TextEdit, string, error) {
	if sol == nil || f == nil {
		return nil, "", fmt.Errorf("cannot auto-fix nil solution or finding: %w", ErrNotFixable)
	}
	name, stepIdx, ok := parseResolveStepLocation(f.Location)
	if !ok {
		return nil, "", fmt.Errorf("cannot parse resolve step location %q: %w", f.Location, ErrNotFixable)
	}
	res, exists := sol.Spec.Resolvers[name]
	if !exists || res == nil || res.Resolve == nil || stepIdx < 0 || stepIdx >= len(res.Resolve.With) {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q: step %d not found: %w", name, stepIdx, ErrNotFixable)
	}
	if parameterSourceHasDefault(res.Resolve.With[stepIdx]) {
		return nil, "", nil
	}
	if !isPreferParameterDefaultPair(res, stepIdx) {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q at resolve.with[%d]: step pair is not eligible: %w", name, stepIdx, ErrNotFixable)
	}

	raw := sol.RawContent()
	if len(raw) == 0 {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q: empty source content: %w", name, ErrNotFixable)
	}
	nodes, err := refindex.NodeMap(raw)
	if err != nil {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q: %w: %w", name, err, ErrNotFixable)
	}
	sm, err := sourcepos.BuildSourceMap(raw, "")
	if err != nil {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q: %w: %w", name, err, ErrNotFixable)
	}
	li := sourcepos.NewLineIndex(raw, "")

	eol := "\n"
	if bytes.Contains(raw, []byte("\r\n")) {
		eol = "\r\n"
	}

	withPath := fmt.Sprintf("spec.resolvers.%s.resolve.with", name)
	if _, present := nodes[withPath]; !present {
		withPath = fmt.Sprintf("resolvers.%s.resolve.with", name)
	}
	withNode := nodes[withPath]
	if withNode == nil || withNode.Kind != yaml.SequenceNode || withNode.Style&yaml.FlowStyle != 0 || withNode.Anchor != "" {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q: resolve.with must be a block sequence without anchors: %w", name, ErrNotFixable)
	}

	paramStepPath := fmt.Sprintf("%s[%d]", withPath, stepIdx)
	staticStepPath := fmt.Sprintf("%s[%d]", withPath, stepIdx+1)
	paramNode := nodes[paramStepPath]
	staticNode := nodes[staticStepPath]
	if !isPlainBlockMapping(paramNode) || !isPlainBlockMapping(staticNode) {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q: resolve steps must be plain block mappings without anchors or merges: %w", name, ErrNotFixable)
	}

	paramInputsPath := paramStepPath + ".inputs"
	paramInputsNode := nodes[paramInputsPath]
	paramInputsKeyPos, hasParamInputsPos := sm.Get(paramInputsPath)
	if paramInputsNode == nil || !hasParamInputsPos || paramInputsNode.Kind != yaml.MappingNode || paramInputsNode.Anchor != "" || mappingHasMergeOrAlias(paramInputsNode) {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q: parameter inputs mapping is missing or uses anchors/merges: %w", name, ErrNotFixable)
	}

	staticInputsPath := staticStepPath + ".inputs"
	staticInputsNode := nodes[staticInputsPath]
	staticValPath := staticInputsPath + "." + staticValueInput
	staticValNode := nodes[staticValPath]
	if staticInputsNode == nil || staticValNode == nil || staticInputsNode.Anchor != "" || nodeHasAnchorOrAlias(staticValNode) {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q: static value uses anchors or aliases: %w", name, ErrNotFixable)
	}

	insertDefaultEdit, err := buildDefaultInsertEdit(raw, li, sm, paramInputsKeyPos, paramInputsNode, staticInputsNode, staticValPath, staticValNode, eol)
	if err != nil {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q: %w: %w", name, err, ErrNotFixable)
	}

	deleteStaticEdit, err := buildDeleteSequenceStepEdit(raw, li, staticNode)
	if err != nil {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q: %w: %w", name, err, ErrNotFixable)
	}

	edits := make([]refactor.TextEdit, 0, 3)
	step := res.Resolve.With[stepIdx]
	if stepIdx+1 == len(res.Resolve.With)-1 && step.OnError == "" &&
		step.ContinueOnError != nil && step.ContinueOnError.Expr != nil &&
		strings.TrimSpace(string(*step.ContinueOnError.Expr)) == "true" {
		if coeEdit, ok := buildRemoveContinueOnErrorEdit(raw, li, sm, nodes, paramNode, paramStepPath+".continueOnError"); ok {
			edits = append(edits, coeEdit)
		}
	}
	edits = append(edits, insertDefaultEdit, deleteStaticEdit)
	sortTextEditsForLSP(edits)

	wantDefault := res.Resolve.With[stepIdx+1].Inputs[staticValueInput].Literal
	if err := validateParameterDefaultFixPreview(raw, edits, name, stepIdx, wantDefault); err != nil {
		return nil, "", fmt.Errorf("cannot auto-fix resolver %q: %w: %w", name, err, ErrNotFixable)
	}

	return edits, fmt.Sprintf("moved static fallback value into 'default' on resolver %q (resolve.with[%d])", name, stepIdx), nil
}

func validateParameterDefaultFixPreview(raw []byte, edits []refactor.TextEdit, resolverName string, stepIdx int, wantDefault any) error {
	preview, err := refactor.Apply(raw, edits)
	if err != nil {
		return err
	}
	var checkDoc yaml.Node
	if err := yaml.Unmarshal(preview, &checkDoc); err != nil {
		return err
	}
	var postSol solution.Solution
	if err := postSol.LoadFromBytesLenient(preview); err != nil {
		return err
	}
	postRes, ok := postSol.Spec.Resolvers[resolverName]
	if !ok || postRes == nil || postRes.Resolve == nil || stepIdx >= len(postRes.Resolve.With) {
		return fmt.Errorf("fixed resolver %q missing step %d", resolverName, stepIdx)
	}
	gotRef, hasDefault := postRes.Resolve.With[stepIdx].Inputs[parameterDefaultInput]
	if !hasDefault || !inspect.IsLiteralValueRef(gotRef) {
		return fmt.Errorf("fixed resolver %q default did not parse as a literal value", resolverName)
	}
	if !reflect.DeepEqual(wantDefault, gotRef.Literal) {
		return fmt.Errorf("fixed default value mismatch: got %#v, want %#v", gotRef.Literal, wantDefault)
	}
	return nil
}

func parseResolveStepLocation(loc string) (name string, idx int, ok bool) {
	loc = strings.TrimPrefix(loc, "spec.")
	if !strings.HasPrefix(loc, "resolvers.") {
		return "", 0, false
	}
	prefix, stepIdx, hasIdx := splitIndexedLocation(loc)
	if !hasIdx || !strings.HasSuffix(prefix, ".resolve.with") {
		return "", 0, false
	}
	resName := strings.TrimSuffix(strings.TrimPrefix(prefix, "resolvers."), ".resolve.with")
	if resName == "" || strings.Contains(resName, ".") {
		return "", 0, false
	}
	return resName, stepIdx, true
}

func isPlainBlockMapping(n *yaml.Node) bool {
	return n != nil &&
		n.Kind == yaml.MappingNode &&
		n.Style&yaml.FlowStyle == 0 &&
		n.Anchor == "" &&
		!mappingHasMergeOrAlias(n)
}

func mappingHasMergeOrAlias(n *yaml.Node) bool {
	if n == nil || n.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		v := n.Content[i+1]
		if k.Value == "<<" || k.Kind == yaml.AliasNode || v.Kind == yaml.AliasNode {
			return true
		}
	}
	return false
}

func nodeHasAnchorOrAlias(n *yaml.Node) bool {
	if n == nil {
		return false
	}
	if n.Anchor != "" || n.Kind == yaml.AliasNode {
		return true
	}
	for _, child := range n.Content {
		if nodeHasAnchorOrAlias(child) {
			return true
		}
	}
	return false
}

// sortTextEditsForLSP orders edits by document position and places zero-width
// insertions before deletions/replacements that share the same start position,
// satisfying LSP WorkspaceEdit ordering rules.
func sortTextEditsForLSP(edits []refactor.TextEdit) {
	sort.SliceStable(edits, func(i, j int) bool {
		a, b := edits[i].Range, edits[j].Range
		if a.Start.Line != b.Start.Line {
			return a.Start.Line < b.Start.Line
		}
		if a.Start.Column != b.Start.Column {
			return a.Start.Column < b.Start.Column
		}
		if a.End.Line != b.End.Line {
			return a.End.Line < b.End.Line
		}
		return a.End.Column < b.End.Column
	})
}

func buildDefaultInsertEdit(
	raw []byte,
	li *sourcepos.LineIndex,
	sm *sourcepos.SourceMap,
	paramInputsKeyPos sourcepos.Position,
	paramInputsNode *yaml.Node,
	staticInputsNode *yaml.Node,
	staticValPath string,
	staticValNode *yaml.Node,
	eol string,
) (refactor.TextEdit, error) {
	if paramInputsNode.Style&yaml.FlowStyle != 0 {
		inlineVal, ok := extractInlineValueSource(raw, li, staticValNode)
		if !ok {
			return refactor.TextEdit{}, fmt.Errorf("cannot splice multi-line default into flow-style parameter inputs")
		}
		if staticValNode.Kind == yaml.ScalarNode && staticValNode.Style == 0 && strings.ContainsAny(inlineVal, ",[]{}:#") {
			inlineVal = strconv.Quote(staticValNode.Value)
		}
		return buildFlowInputsDefaultInsertEdit(raw, li, paramInputsNode, inlineVal)
	}

	if len(paramInputsNode.Content) > 0 && paramInputsNode.Content[0].Line <= paramInputsKeyPos.Line {
		return refactor.TextEdit{}, fmt.Errorf("unsupported inline mapping layout under parameter inputs")
	}

	childIndent := (paramInputsKeyPos.Column - 1) + 2
	if len(paramInputsNode.Content) > 0 && paramInputsNode.Content[0].Column > paramInputsKeyPos.Column {
		childIndent = paramInputsNode.Content[0].Column - 1
	}

	insertAfterLine := paramInputsKeyPos.Line
	if n := len(paramInputsNode.Content); n >= 2 {
		lastKey := paramInputsNode.Content[n-2]
		lastVal := paramInputsNode.Content[n-1]
		insertAfterLine = scanContentEndLine(raw, li, lastKey.Line, lastKey.Column-1, lastVal)
	}

	defaultEntry, err := renderBlockDefaultEntry(raw, li, sm, staticInputsNode, staticValPath, staticValNode, childIndent, eol)
	if err != nil {
		return refactor.TextEdit{}, err
	}

	if insertAfterLine >= li.Len() {
		pos := li.Position(len(raw))
		return refactor.TextEdit{
			Range:   sourcepos.Range{Start: pos, End: pos},
			NewText: eol + defaultEntry + eol,
		}, nil
	}
	insertByte := li.Offset(sourcepos.Position{Line: insertAfterLine + 1, Column: 1})
	pos := li.Position(insertByte)
	return refactor.TextEdit{
		Range:   sourcepos.Range{Start: pos, End: pos},
		NewText: defaultEntry + eol,
	}, nil
}

func buildFlowInputsDefaultInsertEdit(raw []byte, li *sourcepos.LineIndex, flowMap *yaml.Node, inlineVal string) (refactor.TextEdit, error) {
	start := li.Offset(sourcepos.Position{Line: flowMap.Line, Column: flowMap.Column})
	end, ok := scanBalancedFlowEnd(raw, start)
	if !ok || end <= start+1 || raw[end-1] != '}' {
		return refactor.TextEdit{}, fmt.Errorf("cannot locate closing brace of flow-style parameter inputs")
	}
	if bytes.ContainsRune(raw[start:end], '\n') {
		return refactor.TextEdit{}, fmt.Errorf("multi-line flow-style parameter inputs are not supported")
	}

	closeBrace := end - 1
	trimPos := closeBrace
	for trimPos > start+1 && (raw[trimPos-1] == ' ' || raw[trimPos-1] == '\t') {
		trimPos--
	}
	trailingSpaces := string(raw[trimPos:closeBrace])
	sep := ", "
	if trimPos > start+1 && raw[trimPos-1] == ',' {
		sep = " "
	}
	return refactor.TextEdit{
		Range:   li.Range(trimPos, closeBrace),
		NewText: sep + "default: " + inlineVal + trailingSpaces,
	}, nil
}

func renderBlockDefaultEntry(
	raw []byte,
	li *sourcepos.LineIndex,
	sm *sourcepos.SourceMap,
	staticInputsNode *yaml.Node,
	staticValPath string,
	staticValNode *yaml.Node,
	targetIndent int,
	eol string,
) (string, error) {
	if inlineVal, ok := extractInlineValueSource(raw, li, staticValNode); ok {
		return strings.Repeat(" ", targetIndent) + "default: " + inlineVal, nil
	}

	if staticInputsNode.Style&yaml.FlowStyle != 0 {
		return "", fmt.Errorf("multi-line flow static inputs cannot be rewritten cleanly")
	}
	valKeyPos, ok := sm.Get(staticValPath)
	if !ok || valKeyPos.Line < 1 {
		return "", fmt.Errorf("cannot locate static value key")
	}

	valKeyIndent := valKeyPos.Column - 1
	endLine := scanContentEndLine(raw, li, valKeyPos.Line, valKeyIndent, staticValNode)
	delta := targetIndent - valKeyIndent

	var out strings.Builder
	for l := valKeyPos.Line; l <= endLine; l++ {
		if l > valKeyPos.Line {
			out.WriteString(eol)
		}
		lb := lineWithoutCR(raw, li, l)
		if l == valKeyPos.Line {
			if valKeyIndent >= len(lb) || !bytes.HasPrefix(lb[valKeyIndent:], []byte(staticValueInput+":")) {
				return "", fmt.Errorf("unexpected static value key syntax on line %d", l)
			}
			suffix := string(lb[valKeyIndent+len(staticValueInput):])
			out.WriteString(strings.Repeat(" ", targetIndent))
			out.WriteString(parameterDefaultInput)
			out.WriteString(suffix)
			continue
		}
		if isBlankBytes(lb) {
			continue
		}
		ind := countLeadingSpaces(lb)
		if bytes.IndexByte(lb[:ind], '\t') >= 0 {
			return "", fmt.Errorf("tab indentation in multi-line static value is not supported")
		}
		newInd := ind + delta
		if newInd < 0 {
			return "", fmt.Errorf("invalid negative indentation in multi-line static value")
		}
		out.WriteString(strings.Repeat(" ", newInd))
		out.Write(lb[ind:])
	}
	return out.String(), nil
}

// extractInlineValueSource extracts the exact single-line YAML literal slice
// for a plain/quoted scalar or a single-line flow sequence/mapping. Multi-line
// or block-style values return ok=false so the block re-indenter handles them.
func extractInlineValueSource(raw []byte, li *sourcepos.LineIndex, n *yaml.Node) (string, bool) {
	if n == nil || n.Line < 1 || n.Column < 1 {
		return "", false
	}
	start := li.Offset(sourcepos.Position{Line: n.Line, Column: n.Column})
	if start < 0 || start >= len(raw) {
		return "", false
	}

	switch n.Kind {
	case yaml.ScalarNode:
		if n.Style&yaml.TaggedStyle != 0 {
			return "", false
		}
		if n.Style == yaml.DoubleQuotedStyle {
			end, ok := scanDoubleQuotedEnd(raw, start)
			if !ok {
				return "", false
			}
			return string(raw[start:end]), true
		}
		if n.Style == yaml.SingleQuotedStyle {
			end, ok := scanSingleQuotedEnd(raw, start)
			if !ok {
				return "", false
			}
			return string(raw[start:end]), true
		}
		if n.Style == 0 {
			if strings.ContainsRune(n.Value, '\n') || n.Value == "" {
				return "", false
			}
			end := start + len(n.Value)
			if end > len(raw) || string(raw[start:end]) != n.Value {
				return "", false
			}
			return n.Value, true
		}
		return "", false

	case yaml.SequenceNode, yaml.MappingNode:
		if n.Style&yaml.FlowStyle == 0 {
			return "", false
		}
		end, ok := scanBalancedFlowEnd(raw, start)
		if !ok || bytes.ContainsRune(raw[start:end], '\n') {
			return "", false
		}
		return string(raw[start:end]), true

	case yaml.DocumentNode, yaml.AliasNode:
		return "", false

	default:
		return "", false
	}
}

func scanDoubleQuotedEnd(raw []byte, start int) (int, bool) {
	if start >= len(raw) || raw[start] != '"' {
		return 0, false
	}
	for i := start + 1; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			i++
		case '"':
			return i + 1, true
		case '\n', '\r':
			return 0, false
		}
	}
	return 0, false
}

func scanSingleQuotedEnd(raw []byte, start int) (int, bool) {
	if start >= len(raw) || raw[start] != '\'' {
		return 0, false
	}
	for i := start + 1; i < len(raw); i++ {
		switch raw[i] {
		case '\'':
			if i+1 < len(raw) && raw[i+1] == '\'' {
				i++
				continue
			}
			return i + 1, true
		case '\n', '\r':
			return 0, false
		}
	}
	return 0, false
}

func scanBalancedFlowEnd(raw []byte, start int) (int, bool) {
	if start >= len(raw) || (raw[start] != '[' && raw[start] != '{') {
		return 0, false
	}
	depth := 0
	for i := start; i < len(raw); i++ {
		switch raw[i] {
		case '"':
			end, ok := scanDoubleQuotedEnd(raw, i)
			if !ok {
				return 0, false
			}
			i = end - 1
		case '\'':
			end, ok := scanSingleQuotedEnd(raw, i)
			if !ok {
				return 0, false
			}
			i = end - 1
		case '[', '{':
			depth++
		case ']', '}':
			depth--
			if depth == 0 {
				return i + 1, true
			}
			if depth < 0 {
				return 0, false
			}
		case '\n', '\r':
			return 0, false
		}
	}
	return 0, false
}

func buildDeleteSequenceStepEdit(raw []byte, li *sourcepos.LineIndex, stepNode *yaml.Node) (refactor.TextEdit, error) {
	markerLine, markerIndent, ok := findSequenceMarkerLine(raw, li, stepNode.Line)
	if !ok {
		return refactor.TextEdit{}, fmt.Errorf("static step at line %d does not begin with a block sequence marker", stepNode.Line)
	}
	endLine := scanStepBlockEndLine(raw, li, stepNode, markerLine, markerIndent)
	startByte := li.Offset(sourcepos.Position{Line: markerLine, Column: 1})
	endByte := len(raw)
	if endLine < li.Len() {
		endByte = li.Offset(sourcepos.Position{Line: endLine + 1, Column: 1})
	}
	return refactor.TextEdit{
		Range:   li.Range(startByte, endByte),
		NewText: "",
	}, nil
}

func buildRemoveContinueOnErrorEdit(
	raw []byte,
	li *sourcepos.LineIndex,
	sm *sourcepos.SourceMap,
	nodes map[string]*yaml.Node,
	paramNode *yaml.Node,
	coePath string,
) (refactor.TextEdit, bool) {
	coeNode, ok := nodes[coePath]
	if !ok || coeNode == nil || nodeHasAnchorOrAlias(coeNode) {
		return refactor.TextEdit{}, false
	}
	coeKeyPos, ok := sm.Get(coePath)
	if !ok || coeKeyPos.Line < 1 {
		return refactor.TextEdit{}, false
	}
	markerLine, _, ok := findSequenceMarkerLine(raw, li, paramNode.Line)
	if !ok {
		return refactor.TextEdit{}, false
	}

	if coeKeyPos.Line > markerLine {
		endLine := scanContentEndLine(raw, li, coeKeyPos.Line, coeKeyPos.Column-1, coeNode)
		startByte := li.Offset(sourcepos.Position{Line: coeKeyPos.Line, Column: 1})
		endByte := len(raw)
		if endLine < li.Len() {
			endByte = li.Offset(sourcepos.Position{Line: endLine + 1, Column: 1})
		}
		return refactor.TextEdit{
			Range:   li.Range(startByte, endByte),
			NewText: "",
		}, true
	}

	// Handle '- continueOnError: true' on the sequence marker line by deleting
	// from 'continueOnError' through the indentation of the following sibling key.
	if coeKeyPos.Line == markerLine && coeNode.Kind == yaml.ScalarNode && coeKeyPos.Line < li.Len() {
		nextLineBytes := lineWithoutCR(raw, li, coeKeyPos.Line+1)
		nextIndent := countLeadingSpaces(nextLineBytes)
		if !isBlankBytes(nextLineBytes) && !isCommentLine(nextLineBytes) && nextIndent == coeKeyPos.Column-1 {
			startByte := li.Offset(coeKeyPos)
			endByte := li.Offset(sourcepos.Position{Line: coeKeyPos.Line + 1, Column: 1}) + nextIndent
			return refactor.TextEdit{
				Range:   li.Range(startByte, endByte),
				NewText: "",
			}, true
		}
	}
	return refactor.TextEdit{}, false
}

func findSequenceMarkerLine(raw []byte, li *sourcepos.LineIndex, nodeLine int) (markerLine, markerIndent int, ok bool) {
	for l := nodeLine; l >= 1; l-- {
		lb := lineWithoutCR(raw, li, l)
		if l < nodeLine && (isBlankBytes(lb) || isCommentLine(lb)) {
			continue
		}
		ind := countLeadingSpaces(lb)
		if isDashMarker(lb, ind) {
			return l, ind, true
		}
		if l < nodeLine {
			break
		}
	}
	return 0, 0, false
}

func isDashMarker(lb []byte, indent int) bool {
	if indent >= len(lb) || lb[indent] != '-' {
		return false
	}
	if indent+1 >= len(lb) {
		return true
	}
	return lb[indent+1] == ' ' || lb[indent+1] == '\t'
}

// scanStepBlockEndLine returns the last line belonging to a sequence item block
// indented at ownIndent, floored at stepNode's AST extent and including comments
// indented inside the item while excluding trailing blank lines.
func scanStepBlockEndLine(raw []byte, li *sourcepos.LineIndex, stepNode *yaml.Node, startLine, ownIndent int) int {
	return scanYAMLNodeEndLine(raw, li, stepNode, startLine, ownIndent, true)
}

// scanContentEndLine returns the last non-blank content line belonging to a
// mapping entry whose key sits at ownIndent and whose value is valNode. Trailing
// YAML comments after the value stay in place rather than being swallowed.
func scanContentEndLine(raw []byte, li *sourcepos.LineIndex, startLine, ownIndent int, valNode *yaml.Node) int {
	return scanYAMLNodeEndLine(raw, li, valNode, startLine, ownIndent, false)
}

func scanYAMLNodeEndLine(
	raw []byte,
	li *sourcepos.LineIndex,
	node *yaml.Node,
	startLine int,
	ownIndent int,
	includeTrailingComments bool,
) int {
	minEnd, tailNode := maxLineNode(node)
	if minEnd < startLine {
		minEnd = startLine
	}
	last := minEnd

	if tailNode != nil && tailNode.Kind == yaml.ScalarNode {
		if tailNode.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
			if blockEnd := scanBlockScalarEndLine(raw, li, tailNode, ownIndent); blockEnd > last {
				last = blockEnd
			}
			if !includeTrailingComments {
				return last
			}
		} else if tailNode.Style&(yaml.DoubleQuotedStyle|yaml.SingleQuotedStyle) != 0 {
			if quotedEnd := scanQuotedScalarEndLine(raw, li, tailNode); quotedEnd > last {
				last = quotedEnd
			}
		}
	}

	total := li.Len()
	for l := last + 1; l <= total; l++ {
		lb := lineWithoutCR(raw, li, l)
		if isBlankBytes(lb) {
			continue
		}
		if countLeadingSpaces(lb) <= ownIndent {
			break
		}
		if isCommentLine(lb) {
			if includeTrailingComments {
				last = l
			}
			continue
		}
		last = l
	}
	return last
}

func maxLineNode(n *yaml.Node) (int, *yaml.Node) {
	if n == nil {
		return 0, nil
	}
	maxLine := n.Line
	best := n
	for _, child := range n.Content {
		childLine, childBest := maxLineNode(child)
		if childLine >= maxLine && childBest != nil {
			maxLine = childLine
			best = childBest
		}
	}
	return maxLine, best
}

func scanBlockScalarEndLine(raw []byte, li *sourcepos.LineIndex, scalarNode *yaml.Node, fallbackOwnIndent int) int {
	headerLine := scalarNode.Line
	if headerLine < 1 || headerLine > li.Len() {
		return headerLine
	}
	headerBytes := lineWithoutCR(raw, li, headerLine)
	ownerIndent := fallbackOwnIndent
	if lineInd := countLeadingSpaces(headerBytes); lineInd > ownerIndent {
		ownerIndent = lineInd
	}
	scalarIndent := parseBlockScalarIndentIndicator(headerBytes, scalarNode.Column-1, ownerIndent)

	last := headerLine
	total := li.Len()
	for l := headerLine + 1; l <= total; l++ {
		lb := lineWithoutCR(raw, li, l)
		if isBlankBytes(lb) {
			continue
		}
		ind := countLeadingSpaces(lb)
		if scalarIndent == 0 {
			if ind <= ownerIndent {
				break
			}
			scalarIndent = ind
			last = l
			continue
		}
		if ind < scalarIndent {
			break
		}
		last = l
	}
	return last
}

func parseBlockScalarIndentIndicator(headerBytes []byte, colIdx, ownerIndent int) int {
	if colIdx < 0 {
		colIdx = 0
	}
	pos := -1
	for i := colIdx; i < len(headerBytes); i++ {
		if headerBytes[i] == '#' {
			break
		}
		if headerBytes[i] == '|' || headerBytes[i] == '>' {
			pos = i
			break
		}
	}
	if pos < 0 {
		return 0
	}
	for i := pos + 1; i < len(headerBytes); i++ {
		ch := headerBytes[i]
		if ch == '+' || ch == '-' {
			continue
		}
		if ch >= '1' && ch <= '9' {
			return ownerIndent + int(ch-'0')
		}
		break
	}
	return 0
}

func scanQuotedScalarEndLine(raw []byte, li *sourcepos.LineIndex, n *yaml.Node) int {
	if n == nil || n.Line < 1 || n.Column < 1 {
		return 0
	}
	start := li.Offset(sourcepos.Position{Line: n.Line, Column: n.Column})
	if start < 0 || start >= len(raw) {
		return n.Line
	}
	quote := raw[start]
	if quote != '"' && quote != '\'' {
		return n.Line
	}
	for i := start + 1; i < len(raw); i++ {
		if quote == '"' && raw[i] == '\\' {
			i++
			continue
		}
		if quote == '\'' && raw[i] == '\'' && i+1 < len(raw) && raw[i+1] == '\'' {
			i++
			continue
		}
		if raw[i] == quote {
			return li.Position(i).Line
		}
	}
	return n.Line
}

func lineWithoutCR(raw []byte, li *sourcepos.LineIndex, line int) []byte {
	s := li.Offset(sourcepos.Position{Line: line, Column: 1})
	e := li.Offset(sourcepos.Position{Line: line, Column: maxFixLineColumn})
	lb := raw[s:e]
	if len(lb) > 0 && lb[len(lb)-1] == '\r' {
		lb = lb[:len(lb)-1]
	}
	return lb
}

func countLeadingSpaces(lb []byte) int {
	n := 0
	for n < len(lb) && lb[n] == ' ' {
		n++
	}
	return n
}

func isBlankBytes(lb []byte) bool {
	for _, b := range lb {
		if b != ' ' && b != '\t' && b != '\r' {
			return false
		}
	}
	return true
}

func isCommentLine(lb []byte) bool {
	ind := countLeadingSpaces(lb)
	return ind < len(lb) && lb[ind] == '#'
}
