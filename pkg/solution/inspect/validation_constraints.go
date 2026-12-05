// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package inspect

import (
	"context"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/google/cel-go/cel"
	"github.com/oakwood-commons/scafctl/pkg/celexp"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	exprpb "google.golang.org/genproto/googleapis/api/expr/v1alpha1"
)

// ParamValidation holds statically extractable validation constraints from a
// parameter resolver's unconditional validation rules. Dynamic expressions or
// conditional rules that depend on runtime state are intentionally omitted so
// generated JSON Schemas never over-constrain valid inputs.
type ParamValidation struct {
	Patterns         []string `json:"patterns,omitempty" yaml:"patterns,omitempty" doc:"Required regular expression patterns" maxItems:"50"`
	NotPatterns      []string `json:"notPatterns,omitempty" yaml:"notPatterns,omitempty" doc:"Forbidden regular expression patterns" maxItems:"50"`
	Minimum          *float64 `json:"minimum,omitempty" yaml:"minimum,omitempty" doc:"Inclusive lower numeric bound" example:"1"`
	ExclusiveMinimum *float64 `json:"exclusiveMinimum,omitempty" yaml:"exclusiveMinimum,omitempty" doc:"Exclusive lower numeric bound" example:"0"`
	Maximum          *float64 `json:"maximum,omitempty" yaml:"maximum,omitempty" doc:"Inclusive upper numeric bound" example:"100"`
	ExclusiveMaximum *float64 `json:"exclusiveMaximum,omitempty" yaml:"exclusiveMaximum,omitempty" doc:"Exclusive upper numeric bound" example:"100"`
	MinSize          *int     `json:"minSize,omitempty" yaml:"minSize,omitempty" doc:"Inclusive minimum length, item count, or property count" maximum:"1048576" example:"1"`
	MaxSize          *int     `json:"maxSize,omitempty" yaml:"maxSize,omitempty" doc:"Inclusive maximum length, item count, or property count" maximum:"1048576" example:"253"`
	Enum             []any    `json:"enum,omitempty" yaml:"enum,omitempty" doc:"Statically required literal values" maxItems:"200"`
}

func (v *ParamValidation) isEmpty() bool {
	return v == nil || (len(v.Patterns) == 0 &&
		len(v.NotPatterns) == 0 &&
		v.Minimum == nil &&
		v.ExclusiveMinimum == nil &&
		v.Maximum == nil &&
		v.ExclusiveMaximum == nil &&
		v.MinSize == nil &&
		v.MaxSize == nil &&
		v.Enum == nil)
}

func (v *ParamValidation) addPattern(p string) {
	for _, existing := range v.Patterns {
		if existing == p {
			return
		}
	}
	v.Patterns = append(v.Patterns, p)
}

func (v *ParamValidation) addNotPattern(p string) {
	for _, existing := range v.NotPatterns {
		if existing == p {
			return
		}
	}
	v.NotPatterns = append(v.NotPatterns, p)
}

func (v *ParamValidation) raiseMinimum(n float64) {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return
	}
	if v.Minimum == nil || n > *v.Minimum {
		val := n
		v.Minimum = &val
	}
}

func (v *ParamValidation) raiseExclusiveMinimum(n float64) {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return
	}
	if v.ExclusiveMinimum == nil || n > *v.ExclusiveMinimum {
		val := n
		v.ExclusiveMinimum = &val
	}
}

func (v *ParamValidation) lowerMaximum(n float64) {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return
	}
	if v.Maximum == nil || n < *v.Maximum {
		val := n
		v.Maximum = &val
	}
}

func (v *ParamValidation) lowerExclusiveMaximum(n float64) {
	if math.IsNaN(n) || math.IsInf(n, 0) {
		return
	}
	if v.ExclusiveMaximum == nil || n < *v.ExclusiveMaximum {
		val := n
		v.ExclusiveMaximum = &val
	}
}

func (v *ParamValidation) raiseMinSize(n int) {
	if n < 0 {
		return
	}
	if v.MinSize == nil || n > *v.MinSize {
		val := n
		v.MinSize = &val
	}
}

func (v *ParamValidation) lowerMaxSize(n int) {
	if n < 0 {
		return
	}
	if v.MaxSize == nil || n < *v.MaxSize {
		val := n
		v.MaxSize = &val
	}
}

func (v *ParamValidation) mergeEnum(vals []any, sensitive bool) {
	if sensitive || len(vals) == 0 {
		return
	}
	sorted := dedupeSortAny(vals)
	if v.Enum == nil {
		v.Enum = sorted
		return
	}
	// Intersect consecutive enum rules because every validation step must pass.
	allowed := make(map[string]struct{}, len(sorted))
	for _, candidate := range sorted {
		allowed[enumValueKey(candidate)] = struct{}{}
	}
	kept := make([]any, 0, len(v.Enum))
	for _, existing := range v.Enum {
		if _, ok := allowed[enumValueKey(existing)]; ok {
			kept = append(kept, existing)
		}
	}
	v.Enum = kept
}

func enumValueKey(val any) string {
	switch x := val.(type) {
	case string:
		return "s:" + x
	case bool:
		if x {
			return "b:true"
		}
		return "b:false"
	default:
		if numKey, ok := canonicalNumericKey(val); ok {
			return "n:" + numKey
		}
		return "o"
	}
}

// canonicalNumericKey formats integer and floating-point values into a common
// comparison key so equal numeric values (such as 10 and 10.0) match while
// preserving significant integer zeroes (1 vs 10 vs 100) and full 64-bit
// integer precision.
func canonicalNumericKey(val any) (string, bool) {
	const maxExactFloatInt = 1 << 53
	if val == nil {
		return "", false
	}
	rv := reflect.ValueOf(val)
	switch {
	case rv.CanInt():
		return strconv.FormatInt(rv.Int(), 10), true
	case rv.CanUint():
		return strconv.FormatUint(rv.Uint(), 10), true
	case rv.CanFloat():
		return formatCanonicalFloat(rv.Float(), maxExactFloatInt), true
	default:
		return "", false
	}
}

func formatCanonicalFloat(f, maxExactInt float64) string {
	if f == 0 {
		return "0"
	}
	if !math.IsNaN(f) && !math.IsInf(f, 0) && f == math.Trunc(f) && f >= -maxExactInt && f <= maxExactInt {
		return strconv.FormatInt(int64(f), 10)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// resolverHasActiveTransform reports whether rslvr defines at least one
// non-disabled transform step, meaning its post-transform type, validation
// rules, and workflow when-clauses apply to the transformed output rather than
// the raw user-supplied parameter input.
func resolverHasActiveTransform(rslvr *resolver.Resolver) bool {
	if rslvr == nil || rslvr.Transform == nil || len(rslvr.Transform.With) == 0 {
		return false
	}
	if isStaticallyDisabledCondition(rslvr.Transform.When) {
		return false
	}
	for _, step := range rslvr.Transform.With {
		if !isStaticallyDisabledCondition(step.When) {
			return true
		}
	}
	return false
}

// extractResolverValidation inspects unconditional validation-provider rules on
// rslvr and extracts static JSON Schema-compatible constraints.
func extractResolverValidation(ctx context.Context, rslvr *resolver.Resolver) *ParamValidation {
	return extractResolverValidationForSensitivity(ctx, rslvr, rslvr != nil && rslvr.Sensitive)
}

func extractResolverValidationForSensitivity(ctx context.Context, rslvr *resolver.Resolver, sensitive bool) *ParamValidation {
	if rslvr == nil || rslvr.Validate == nil || len(rslvr.Validate.With) == 0 {
		return nil
	}
	if !isUnconditionalCondition(rslvr.When) {
		return nil
	}
	if rslvr.Resolve != nil && !isUnconditionalCondition(rslvr.Resolve.When) {
		return nil
	}
	if resolverHasActiveTransform(rslvr) {
		return nil
	}
	if !isUnconditionalCondition(rslvr.Validate.When) {
		return nil
	}

	out := &ParamValidation{}
	var parseEnv *cel.Env

	for _, step := range rslvr.Validate.With {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		if !isUnconditionalCondition(step.When) {
			continue
		}
		if step.Provider != "validation" || step.Call != "" || step.Inputs == nil {
			continue
		}
		if !validationTargetsSelf(step.Inputs["value"]) {
			continue
		}

		// Never export match or notMatch patterns for sensitive parameters because
		// regex rules can encode secret prefixes, formats, or literal credentials.
		if !sensitive {
			if pat, ok := literalJSONSchemaRegex(step.Inputs["match"]); ok {
				out.addPattern(pat)
			}
			if notPat, ok := literalJSONSchemaRegex(step.Inputs["notMatch"]); ok {
				out.addNotPattern(notPat)
			}
		}

		exprStr, hasExpr := literalNonEmptyString(step.Inputs["expression"])
		failStr, hasFail := literalNonEmptyString(step.Inputs["failWhen"])
		// ValidationProvider rejects specifying both expression and failWhen.
		if hasExpr && hasFail {
			continue
		}
		if !hasExpr && !hasFail {
			continue
		}

		if parseEnv == nil {
			var err error
			parseEnv, err = celexp.NewParseEnv(ctx)
			if err != nil {
				continue
			}
		}

		if hasExpr {
			extractCELValidationConstraints(parseEnv, exprStr, false, sensitive, out)
		} else {
			extractCELValidationConstraints(parseEnv, failStr, true, sensitive, out)
		}
	}

	if out.isEmpty() {
		return nil
	}
	return out
}

func isUnconditionalCondition(cond *resolver.Condition) bool {
	return cond == nil || cond.Expr == nil || strings.TrimSpace(string(*cond.Expr)) == "true"
}

func validationTargetsSelf(valRef *resolver.ValueRef) bool {
	if valRef == nil {
		return true
	}
	if valRef.Expr != nil && valRef.Literal == nil && valRef.Tmpl == nil && valRef.Resolver == nil && valRef.Secret == nil && valRef.Token == nil {
		return strings.TrimSpace(string(*valRef.Expr)) == celexp.VarSelf
	}
	return false
}

func literalNonEmptyString(ref *resolver.ValueRef) (string, bool) {
	if !IsLiteralValueRef(ref) {
		return "", false
	}
	s, ok := ref.Literal.(string)
	if !ok {
		return "", false
	}
	s = strings.TrimSpace(s)
	return s, s != ""
}

func literalJSONSchemaRegex(ref *resolver.ValueRef) (string, bool) {
	if !IsLiteralValueRef(ref) {
		return "", false
	}
	s, ok := ref.Literal.(string)
	if !ok || s == "" {
		return "", false
	}
	return normalizeECMA262Pattern(s)
}

const maxCELValidationDepth = 32

func extractCELValidationConstraints(env *cel.Env, raw string, invert, sensitive bool, out *ParamValidation) {
	parsed, issues := env.Parse(raw)
	if issues != nil && issues.Err() != nil {
		return
	}
	parsedExpr, err := cel.AstToParsedExpr(parsed)
	if err != nil || parsedExpr.GetExpr() == nil {
		return
	}
	walkCELConstraint(parsedExpr.GetExpr(), invert, sensitive, 0, out)
}

func walkCELConstraint(expr *exprpb.Expr, invert, sensitive bool, depth int, out *ParamValidation) {
	if expr == nil || depth > maxCELValidationDepth {
		return
	}
	call := expr.GetCallExpr()
	if call == nil {
		return
	}

	fn := call.GetFunction()
	args := call.GetArgs()

	switch fn {
	case "!_":
		if len(args) == 1 {
			walkCELConstraint(args[0], !invert, sensitive, depth+1, out)
		}
		return

	case "_&&_":
		if !invert {
			// Both conjuncts must hold.
			for _, arg := range args {
				walkCELConstraint(arg, false, sensitive, depth+1, out)
			}
		}
		// Under invert (failWhen: A && B -> !A || !B), neither branch alone is required.
		return

	case "_||_":
		if invert {
			// De Morgan: !(A || B) == !A && !B, so every negated disjunct must hold.
			for _, arg := range args {
				walkCELConstraint(arg, true, sensitive, depth+1, out)
			}
			return
		}
		// Non-inverted disjunction only yields a constraint when the entire subtree
		// reduces to `__self == lit` / `__self in [...]` enum membership.
		if vals, ok := collectSelfDisjunctiveEnum(expr, 0); ok {
			out.mergeEnum(vals, sensitive)
		}
		return

	case "@in":
		if !invert && len(args) == 2 && isSelfIdent(args[0]) {
			if vals, ok := constScalarList(args[1]); ok {
				out.mergeEnum(vals, sensitive)
			}
		}
		return

	case "_==_", "_!=_":
		effectiveNeq := (fn == "_!=_") != invert
		if len(args) != 2 {
			return
		}
		if effectiveNeq {
			// `__self != ""` (or failWhen: `__self == ""`) implies minLength/minSize >= 1.
			if isEmptyStringComparison(args[0], args[1]) || isZeroSizeComparison(args[0], args[1]) {
				out.raiseMinSize(1)
			}
			return
		}
		// Exact equality: `__self == lit` or `size(__self) == N`.
		if val, ok := selfConstComparison(args[0], args[1]); ok {
			out.mergeEnum([]any{val}, sensitive)
			return
		}
		if n, ok := sizeIntComparison(args[0], args[1]); ok && n >= 0 {
			out.raiseMinSize(n)
			out.lowerMaxSize(n)
		}
		return

	case "_<_", "_<=_", "_>_", "_>=_":
		if len(args) != 2 {
			return
		}
		applyRelationalConstraint(fn, args[0], args[1], invert, sensitive, out)
	}
}

func collectSelfDisjunctiveEnum(expr *exprpb.Expr, depth int) ([]any, bool) {
	if expr == nil || depth > maxCELValidationDepth {
		return nil, false
	}
	call := expr.GetCallExpr()
	if call == nil {
		return nil, false
	}
	args := call.GetArgs()
	switch call.GetFunction() {
	case "_||_":
		var combined []any
		for _, arg := range args {
			vals, ok := collectSelfDisjunctiveEnum(arg, depth+1)
			if !ok {
				return nil, false
			}
			combined = append(combined, vals...)
		}
		return combined, len(combined) > 0
	case "_==_":
		if len(args) == 2 {
			if val, ok := selfConstComparison(args[0], args[1]); ok {
				return []any{val}, true
			}
		}
		return nil, false
	case "@in":
		if len(args) == 2 && isSelfIdent(args[0]) {
			return constScalarList(args[1])
		}
		return nil, false
	default:
		return nil, false
	}
}

// applyRelationalConstraint normalizes `<lhs> <op> <rhs>` (with optional negation
// from failWhen) onto `__self` or `size(__self)`. Value-comparison bounds on
// `__self` are omitted when sensitive is true because tight inequalities (such as
// `__self >= 1234 && __self <= 1234`) can reveal secret numeric values.
func applyRelationalConstraint(op string, lhs, rhs *exprpb.Expr, invert, sensitive bool, out *ParamValidation) {
	if invert {
		switch op {
		case "_<_":
			op = "_>=_"
		case "_<=_":
			op = "_>_"
		case "_>_":
			op = "_<=_"
		case "_>=_":
			op = "_<_"
		}
	}

	// Normalize operand order so the subject (__self or size(__self)) is on the left.
	if isSelfIdent(rhs) || isSizeOfSelf(rhs) {
		lhs, rhs = rhs, lhs
		switch op {
		case "_<_":
			op = "_>_"
		case "_<=_":
			op = "_>=_"
		case "_>_":
			op = "_<_"
		case "_>=_":
			op = "_<=_"
		}
	}

	if isSelfIdent(lhs) {
		if sensitive {
			return
		}
		num, ok := constNumericValue(rhs)
		if !ok {
			return
		}
		switch op {
		case "_>=_":
			out.raiseMinimum(num)
		case "_>_":
			out.raiseExclusiveMinimum(num)
		case "_<=_":
			out.lowerMaximum(num)
		case "_<_":
			out.lowerExclusiveMaximum(num)
		}
		return
	}

	if isSizeOfSelf(lhs) {
		n, ok := constIntValue(rhs)
		if !ok {
			return
		}
		switch op {
		case "_>=_":
			if n >= 0 {
				out.raiseMinSize(n)
			}
		case "_>_":
			if n >= -1 && n < math.MaxInt {
				out.raiseMinSize(n + 1)
			}
		case "_<=_":
			if n >= 0 {
				out.lowerMaxSize(n)
			}
		case "_<_":
			if n >= 1 {
				out.lowerMaxSize(n - 1)
			}
		}
	}
}

func isSelfIdent(expr *exprpb.Expr) bool {
	if expr == nil {
		return false
	}
	id := expr.GetIdentExpr()
	return id != nil && id.GetName() == celexp.VarSelf
}

func isSizeOfSelf(expr *exprpb.Expr) bool {
	if expr == nil {
		return false
	}
	call := expr.GetCallExpr()
	if call == nil || call.GetFunction() != "size" {
		return false
	}
	// Global function form: size(__self)
	if call.GetTarget() == nil && len(call.GetArgs()) == 1 {
		return isSelfIdent(call.GetArgs()[0])
	}
	// Receiver macro/member form: __self.size()
	if isSelfIdent(call.GetTarget()) && len(call.GetArgs()) == 0 {
		return true
	}
	return false
}

func isEmptyStringComparison(a, b *exprpb.Expr) bool {
	if isSelfIdent(a) && isEmptyStringConst(b) {
		return true
	}
	return isSelfIdent(b) && isEmptyStringConst(a)
}

func isEmptyStringConst(expr *exprpb.Expr) bool {
	if expr == nil || expr.GetConstExpr() == nil {
		return false
	}
	k, ok := expr.GetConstExpr().GetConstantKind().(*exprpb.Constant_StringValue)
	return ok && k.StringValue == ""
}

func isZeroSizeComparison(a, b *exprpb.Expr) bool {
	if isSizeOfSelf(a) {
		n, ok := constIntValue(b)
		return ok && n == 0
	}
	if isSizeOfSelf(b) {
		n, ok := constIntValue(a)
		return ok && n == 0
	}
	return false
}

func selfConstComparison(a, b *exprpb.Expr) (any, bool) {
	if isSelfIdent(a) {
		return constScalarValue(b)
	}
	if isSelfIdent(b) {
		return constScalarValue(a)
	}
	return nil, false
}

func sizeIntComparison(a, b *exprpb.Expr) (int, bool) {
	if isSizeOfSelf(a) {
		return constIntValue(b)
	}
	if isSizeOfSelf(b) {
		return constIntValue(a)
	}
	return 0, false
}

func constScalarList(expr *exprpb.Expr) ([]any, bool) {
	if expr == nil || expr.GetListExpr() == nil {
		return nil, false
	}
	elems := expr.GetListExpr().GetElements()
	if len(elems) == 0 {
		return nil, false
	}
	vals := make([]any, 0, len(elems))
	for _, el := range elems {
		v, ok := constScalarValue(el)
		if !ok {
			return nil, false
		}
		vals = append(vals, v)
	}
	return vals, true
}

func constScalarValue(expr *exprpb.Expr) (any, bool) {
	if expr == nil {
		return nil, false
	}
	if call := expr.GetCallExpr(); call != nil && call.GetFunction() == "-_" && len(call.GetArgs()) == 1 {
		inner, ok := constScalarValue(call.GetArgs()[0])
		if !ok {
			return nil, false
		}
		switch v := inner.(type) {
		case int64:
			if v == math.MinInt64 {
				return nil, false
			}
			return -v, true
		case float64:
			return -v, true
		default:
			return nil, false
		}
	}
	c := expr.GetConstExpr()
	if c == nil {
		return nil, false
	}
	switch k := c.GetConstantKind().(type) {
	case *exprpb.Constant_StringValue:
		return k.StringValue, true
	case *exprpb.Constant_Int64Value:
		return k.Int64Value, true
	case *exprpb.Constant_Uint64Value:
		if k.Uint64Value <= math.MaxInt64 {
			return int64(k.Uint64Value), true
		}
		return k.Uint64Value, true
	case *exprpb.Constant_DoubleValue:
		return k.DoubleValue, true
	case *exprpb.Constant_BoolValue:
		return k.BoolValue, true
	default:
		return nil, false
	}
}

func constNumericValue(expr *exprpb.Expr) (float64, bool) {
	val, ok := constScalarValue(expr)
	if !ok {
		return 0, false
	}
	return numericAsFloat64(val)
}

// maxExactFloat64Int is 2^53 (9007199254740992), the largest integer magnitude
// representable without rounding in IEEE-754 float64 (and ECMAScript Number /
// JSON.parse). Integer bounds outside [-2^53, 2^53] are conservatively omitted
// so generated JSON Schemas never round bounds and reject valid inputs.
const maxExactFloat64Int = 1 << 53

func numericAsFloat64(val any) (float64, bool) {
	switch v := val.(type) {
	case int:
		if int64(v) < -maxExactFloat64Int || int64(v) > maxExactFloat64Int {
			return 0, false
		}
		return float64(v), true
	case int64:
		if v < -maxExactFloat64Int || v > maxExactFloat64Int {
			return 0, false
		}
		return float64(v), true
	case uint64:
		if v > maxExactFloat64Int {
			return 0, false
		}
		return float64(v), true
	case float64:
		return v, true
	case float32:
		return float64(v), true
	default:
		return 0, false
	}
}

func constIntValue(expr *exprpb.Expr) (int, bool) {
	val, ok := constScalarValue(expr)
	if !ok {
		return 0, false
	}
	switch v := val.(type) {
	case int64:
		if v > math.MaxInt || v < math.MinInt {
			return 0, false
		}
		return int(v), true
	case uint64:
		if v > uint64(math.MaxInt) {
			return 0, false
		}
		return int(v), true
	default:
		return 0, false
	}
}
