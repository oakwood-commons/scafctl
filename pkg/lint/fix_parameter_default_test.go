// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/celprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/parameterprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
	"github.com/oakwood-commons/scafctl/pkg/resolver"
	"github.com/oakwood-commons/scafctl/pkg/scaffold"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLintPreferParameterDefault_DetectionAndNegatives(t *testing.T) {
	t.Parallel()

	t.Run("flags unconditional single-key and alias parameter followed by literal static", func(t *testing.T) {
		t.Parallel()
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: pos-cases
spec:
  resolvers:
    region:
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
          - provider: static
            inputs:
              value: us-east-1
    envAlias:
      type: string
      resolve:
        with:
          - provider: parameter
            continueOnError: true
            inputs:
              keys: [environment, env]
          - provider: static
            inputs:
              value: dev
    secondStepPair:
      type: string
      resolve:
        with:
          - provider: env
            inputs:
              name: REGION_OVERRIDE
          - provider: parameter
            inputs:
              key: fallbackRegion
          - provider: static
            inputs:
              value: us-west-2
`
		sol, err := LoadComposedFromBytes([]byte(raw), "solution.yaml")
		require.NoError(t, err)

		res := Solution(sol, "solution.yaml", nil)
		var gotLocations []string
		for _, f := range res.Findings {
			if f.RuleName == preferParameterDefaultRule {
				assert.Equal(t, SeverityWarning, f.Severity)
				assert.Equal(t, "best-practice", f.Category)
				gotLocations = append(gotLocations, f.Location)
			}
		}
		assert.Equal(t, []string{
			"resolvers.envAlias.resolve.with[0]",
			"resolvers.region.resolve.with[0]",
			"resolvers.secondStepPair.resolve.with[1]",
		}, gotLocations)
	})

	t.Run("emits zero findings for negative cases", func(t *testing.T) {
		t.Parallel()
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: neg-cases
spec:
  calls:
    getParam:
      provider: parameter
      inputs:
        key: viaCall
    getStatic:
      provider: static
      inputs:
        value: fallback
  resolvers:
    envIntermediate:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
          - provider: env
            inputs:
              name: AWS_REGION
          - provider: static
            inputs:
              value: us-east-1
    celFallback:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
          - provider: cel
            inputs:
              expression: "'us-east-1'"
    fetchType:
      resolve:
        with:
          - provider: parameter
            continueOnError: true
            inputs:
              key: configUrl
              type: fetch
          - provider: static
            inputs:
              value: "<offline>"
    dynamicType:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: dynTyped
              type:
                expr: "'string'"
          - provider: static
            inputs:
              value: hello
    incompatibleIntType:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: port
              type: int
          - provider: static
            inputs:
              value: unavailable
    intTypeWithFloatStatic:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: count
              type: int
          - provider: static
            inputs:
              value: 2.0
    intTypeWithUintOverflowStatic:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: huge
              type: int
          - provider: static
            inputs:
              value: 9223372036854775808
    floatTypeWithLargeIntStatic:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: exactId
              type: float
          - provider: static
            inputs:
              value: 9007199254740993
    floatTypeWithIntStatic:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: threshold
              type: float
          - provider: static
            inputs:
              value: 42
    floatTypeWithInfStatic:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: limit
              type: float
          - provider: static
            inputs:
              value: .inf
    mapModeAsMap:
      resolve:
        with:
          - provider: parameter
            inputs:
              keys: [a, b]
              as: map
          - provider: static
            inputs:
              value: {}
    mapModeAll:
      resolve:
        with:
          - provider: parameter
            inputs:
              all: true
          - provider: static
            inputs:
              value: {}
    conditionalParam:
      resolve:
        with:
          - provider: parameter
            when: "true"
            inputs:
              key: condParam
          - provider: static
            inputs:
              value: fallback
    conditionalStatic:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: paramBeforeCondStatic
          - provider: static
            when: "true"
            inputs:
              value: fallback
    alreadyHasDefault:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: defaulted
              default: first
          - provider: static
            inputs:
              value: second
    dynamicStaticExpr:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: computed
          - provider: static
            inputs:
              value:
                expr: "'computed'"
    dynamicNestedStaticMap:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: nested
          - provider: static
            inputs:
              value:
                endpoint:
                  expr: "'https://example.com'"
    secretStatic:
      sensitive: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: token
          - provider: static
            inputs:
              value:
                scrt: api-token
    continueOnErrorFalse:
      resolve:
        with:
          - provider: parameter
            continueOnError: false
            inputs:
              key: strictParam
          - provider: static
            inputs:
              value: unreachable
    onErrorFail:
      resolve:
        with:
          - provider: parameter
            onError: fail
            inputs:
              key: strictLegacy
          - provider: static
            inputs:
              value: unreachable
    untilCondition:
      resolve:
        until: "__self != ''"
        with:
          - provider: parameter
            inputs:
              key: nonBlank
          - provider: static
            inputs:
              value: fallback
    missingKey:
      resolve:
        with:
          - provider: parameter
            inputs: {}
          - provider: static
            inputs:
              value: fallback
    dynamicKeyExpr:
      resolve:
        with:
          - provider: parameter
            inputs:
              key:
                expr: "'region'"
          - provider: static
            inputs:
              value: us-east-1
    dynamicKeysRef:
      resolve:
        with:
          - provider: parameter
            inputs:
              keys:
                rslvr: envSource
          - provider: static
            inputs:
              value: us-east-1
    invalidTypeCase:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: badCase
              type: AUTO
          - provider: static
            inputs:
              value: us-east-1
    emptyTypeString:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: emptyType
              type: ""
          - provider: static
            inputs:
              value: us-east-1
    callBasedSteps:
      resolve:
        with:
          - call: getParam
          - call: getStatic
`
		sol, err := LoadComposedFromBytes([]byte(raw), "solution.yaml")
		require.NoError(t, err)

		res := Solution(sol, "solution.yaml", nil)
		for _, f := range res.Findings {
			assert.NotEqualf(t, preferParameterDefaultRule, f.RuleName, "unexpected finding at %s: %s", f.Location, f.Message)
		}
	})
}

func TestFixPreferParameterDefault_RoundTripAndFormats(t *testing.T) {
	t.Parallel()

	t.Run("rewrites scalar, quoted, flow, and block map/list defaults while preserving comments and removing redundant continueOnError", func(t *testing.T) {
		t.Parallel()
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: fix-param-defaults
  version: 1.0.0
spec:
  resolvers:
    # Leading comment on scalar resolver
    region:
      description: Target region
      type: string
      resolve:
        with:
          - provider: parameter
            continueOnError: true
            inputs:
              key: region # inline key comment
          - provider: static
            inputs:
              value: "us-east-1"

    flowInputs:
      description: Flow inputs map
      resolve:
        with:
          - provider: parameter
            inputs: { key: tier }
          - provider: static
            inputs: { value: standard }

    dbConfig:
      description: Block map default
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: dbConfig
          - provider: static
            inputs:
              value:
                host: localhost
                port: 5432

    allowedEnvs:
      description: Block list default
      type: array
      resolve:
        with:
          - provider: parameter
            inputs:
              keys:
                - environments
                - envs
          - provider: static
            inputs:
              value:
                - dev
                - staging

    banner:
      description: Multiline literal block scalar
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: banner
          - provider: static
            inputs:
              value: |-
                line one
                  indented two
`
		ruleMeta, ok := GetRule(preferParameterDefaultRule)
		require.True(t, ok)
		assert.True(t, ruleMeta.Fixable)
		assert.True(t, Fixable(preferParameterDefaultRule))

		plan, err := ComputeFixPlan([]byte(raw), "solution.yaml", provider.NewRegistry())
		require.NoError(t, err)
		require.True(t, plan.Changed)
		assert.Equal(t, 5, plan.AppliedCount())
		assert.Equal(t, 0, plan.SkippedCount())

		fixed := string(plan.NewContent)
		assert.Contains(t, fixed, "# Leading comment on scalar resolver")
		assert.Contains(t, fixed, "key: region # inline key comment\n              default: \"us-east-1\"")
		assert.NotContains(t, fixed, "continueOnError: true")
		assert.Contains(t, fixed, "inputs: { key: tier, default: standard }")
		assert.Contains(t, fixed, "key: dbConfig\n              default:\n                host: localhost\n                port: 5432")
		assert.Contains(t, fixed, "- envs\n              default:\n                - dev\n                - staging")
		assert.Contains(t, fixed, "key: banner\n              default: |-\n                line one\n                  indented two")
		assert.NotContains(t, fixed, "provider: static")

		// Idempotency: second pass produces zero changes and zero prefer-parameter-default findings.
		second, err := ComputeFixPlan(plan.NewContent, "solution.yaml", provider.NewRegistry())
		require.NoError(t, err)
		assert.False(t, second.Changed)
		assert.Empty(t, second.Outcomes)

		reloaded, err := LoadComposedFromBytes(plan.NewContent, "solution.yaml")
		require.NoError(t, err)
		require.NoError(t, reloaded.ValidateSpec())
		assert.Equal(t, "us-east-1", reloaded.Spec.Resolvers["region"].Resolve.With[0].Inputs["default"].Literal)
		assert.Equal(t, "standard", reloaded.Spec.Resolvers["flowInputs"].Resolve.With[0].Inputs["default"].Literal)
		assert.Equal(t, map[string]any{"host": "localhost", "port": 5432}, reloaded.Spec.Resolvers["dbConfig"].Resolve.With[0].Inputs["default"].Literal)
		assert.Equal(t, []any{"dev", "staging"}, reloaded.Spec.Resolvers["allowedEnvs"].Resolve.With[0].Inputs["default"].Literal)
		assert.Equal(t, "line one\n  indented two", reloaded.Spec.Resolvers["banner"].Resolve.With[0].Inputs["default"].Literal)
	})

	t.Run("handles CRLF line endings, inline marker continueOnError, and multiple pairs in one resolve.with", func(t *testing.T) {
		t.Parallel()
		lf := "apiVersion: scafctl.io/v1\n" +
			"kind: Solution\n" +
			"metadata:\n" +
			"  name: multi-pair\n" +
			"spec:\n" +
			"  resolvers:\n" +
			"    chained:\n" +
			"      resolve:\n" +
			"        with:\n" +
			"          - provider: parameter\n" +
			"            continueOnError: true\n" +
			"            inputs:\n" +
			"              key: first\n" +
			"          - provider: static\n" +
			"            inputs:\n" +
			"              value: one\n" +
			"          - continueOnError: true\n" +
			"            provider: parameter\n" +
			"            inputs:\n" +
			"              key: second\n" +
			"          - provider: static\n" +
			"            inputs:\n" +
			"              value: two\n"
		crlf := strings.ReplaceAll(lf, "\n", "\r\n")

		plan, err := ComputeFixPlan([]byte(crlf), "solution.yaml", provider.NewRegistry())
		require.NoError(t, err)
		require.True(t, plan.Changed)
		assert.Equal(t, 2, plan.AppliedCount())

		fixed := string(plan.NewContent)
		// Non-final step keeps continueOnError: true; final step drops it.
		assert.Contains(t, fixed, "continueOnError: true\r\n            inputs:\r\n              key: first\r\n              default: one\r\n")
		assert.Contains(t, fixed, "          - provider: parameter\r\n            inputs:\r\n              key: second\r\n              default: two\r\n")
		assert.NotContains(t, fixed, "provider: static")
	})

	t.Run("skips anchored static values and flow-style steps safely with ErrNotFixable", func(t *testing.T) {
		t.Parallel()
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: skip-unsafe
spec:
  resolvers:
    anchoredVal:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
          - provider: static
            inputs:
              value: &defRegion us-east-1
    consumer:
      resolve:
        with:
          - provider: static
            inputs:
              value: *defRegion
    flowStep:
      resolve:
        with:
          - { provider: parameter, inputs: { key: env } }
          - { provider: static, inputs: { value: dev } }
`
		plan, err := ComputeFixPlan([]byte(raw), "solution.yaml", provider.NewRegistry())
		require.NoError(t, err)
		assert.False(t, plan.Changed)
		assert.Equal(t, 0, plan.AppliedCount())
		assert.Equal(t, 2, plan.SkippedCount())
		for _, outcome := range plan.Outcomes {
			assert.Contains(t, outcome.Detail, ErrNotFixable.Error())
		}
		assert.Equal(t, raw, string(plan.NewContent))
	})

	t.Run("QuickFixFor surfaces deterministic LSP-ordered edits including continueOnError after inputs, hash block scalars, indentless sequences, and flow-indicator scalars", func(t *testing.T) {
		t.Parallel()
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: quickfix-param
spec:
  resolvers:
    region:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
            continueOnError: true
          - provider: static
            inputs:
              value: us-east-1
    script:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: script
          - provider: static
# unindented comment inside static step
            inputs:
              value: |-
                #!/bin/sh
                # trailing comment inside scalar
    indentlessSeq:
      resolve:
        with:
          - provider: parameter
            inputs:
              keys:
              - env1
              - env2
          - provider: static
            inputs:
              value:
              - alpha
              - beta
    flowCommaVal:
      resolve:
        with:
          - provider: parameter
            inputs: { key: label }
          - provider: static
            inputs:
              value: hello, world
`
		sol := loadQuickFixSolution(t, raw)
		res := Solution(sol, "solution.yaml", nil)
		var regionFinding *Finding
		for _, candidate := range res.Findings {
			if candidate.Location == "resolvers.region.resolve.with[0]" && candidate.RuleName == preferParameterDefaultRule {
				regionFinding = candidate
				break
			}
		}
		require.NotNil(t, regionFinding)

		edits, ok := QuickFixFor(sol, regionFinding, nil)
		require.True(t, ok)
		require.Len(t, edits, 3)
		// Zero-width insert at continueOnError line must precede deletion at the same Start position.
		assert.Equal(t, edits[0].Range.Start, edits[0].Range.End, "first edit at shared start must be zero-width insert")
		assert.Equal(t, edits[0].Range.Start, edits[1].Range.Start, "insert and continueOnError delete share Start")
		assert.Greater(t, edits[1].Range.End.Line, edits[1].Range.Start.Line)

		plan, err := ComputeFixPlan([]byte(raw), "solution.yaml", provider.NewRegistry())
		require.NoError(t, err)
		require.True(t, plan.Changed)
		assert.Equal(t, 4, plan.AppliedCount())
		assert.Equal(t, 0, plan.SkippedCount())

		reloaded, err := LoadComposedFromBytes(plan.NewContent, "solution.yaml")
		require.NoError(t, err)
		assert.Equal(t, "us-east-1", reloaded.Spec.Resolvers["region"].Resolve.With[0].Inputs["default"].Literal)
		assert.Nil(t, reloaded.Spec.Resolvers["region"].Resolve.With[0].ContinueOnError)
		assert.Equal(t, "#!/bin/sh\n# trailing comment inside scalar", reloaded.Spec.Resolvers["script"].Resolve.With[0].Inputs["default"].Literal)
		assert.Equal(t, []any{"alpha", "beta"}, reloaded.Spec.Resolvers["indentlessSeq"].Resolve.With[0].Inputs["default"].Literal)
		assert.Equal(t, "hello, world", reloaded.Spec.Resolvers["flowCommaVal"].Resolve.With[0].Inputs["default"].Literal)
	})
}

func TestCompareFixLocations_StrictWeakOrdering(t *testing.T) {
	t.Parallel()
	samples := []string{
		"resolvers.a.resolve.with[0]",
		"resolvers.x.resolve.with[0]",
		"resolvers.x.resolve.with[0].onError",
		"resolvers.x.resolve.with[1]",
		"resolvers.x.resolve.with[2]",
		"resolvers.x.resolve.with[10]",
		"resolvers.x.resolve.with[bad]",
	}
	assert.True(t, compareFixLocations("resolvers.x.resolve.with[10]", "resolvers.x.resolve.with[2]"))
	assert.True(t, compareFixLocations("resolvers.x.resolve.with[1]", "resolvers.x.resolve.with[0].onError"))
	for _, a := range samples {
		assert.False(t, compareFixLocations(a, a), "irreflexive failed for %s", a)
		for _, b := range samples {
			if compareFixLocations(a, b) {
				assert.False(t, compareFixLocations(b, a), "asymmetric failed for %s vs %s", a, b)
			}
			for _, c := range samples {
				if compareFixLocations(a, b) && compareFixLocations(b, c) {
					assert.True(t, compareFixLocations(a, c), "transitive failed for %s < %s < %s", a, b, c)
				}
			}
		}
	}
}

func TestScaffoldSolution_ZeroPreferParameterDefaultWarnings(t *testing.T) {
	t.Parallel()
	sc := scaffold.Solution(scaffold.Options{
		Name:        "my-solution",
		Description: "A test solution",
	})
	sol, err := LoadComposedFromBytes([]byte(sc.YAML), sc.Filename)
	require.NoError(t, err)
	require.NoError(t, sol.ValidateSpec())

	res := Solution(sol, sc.Filename, provider.NewRegistry())
	for _, f := range res.Findings {
		assert.NotEqualf(t, preferParameterDefaultRule, f.RuleName,
			"scaffolded solution emitted %s at %s: %s", preferParameterDefaultRule, f.Location, f.Message)
	}
}

func TestExamples_ZeroPreferParameterDefaultWarnings(t *testing.T) {
	t.Parallel()

	examplesRoot := filepath.Join("..", "..", "examples")
	info, err := os.Stat(examplesRoot)
	require.NoError(t, err)
	require.True(t, info.IsDir())

	reg := provider.NewRegistry()
	checked := 0

	err = filepath.WalkDir(examplesRoot, func(fpath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d.IsDir() {
			return walkErr
		}
		ext := filepath.Ext(fpath)
		if ext != ".yaml" && ext != ".yml" {
			return nil
		}
		rel, relErr := filepath.Rel(examplesRoot, fpath)
		require.NoError(t, relErr)
		relSlash := filepath.ToSlash(rel)
		assert.NotContains(t, relSlash, "bad-solution", "test fixtures should live under tests/testdata/, not examples/")
		assert.NotContains(t, relSlash, "lint-stress-test", "test fixtures should live under tests/testdata/, not examples/")

		raw, readErr := os.ReadFile(fpath) //nolint:gosec // walking repository examples directory
		require.NoError(t, readErr)

		if lintExampleIfSolution(t, reg, raw, fpath, relSlash) {
			checked++
		}
		return nil
	})
	require.NoError(t, err)
	assert.GreaterOrEqual(t, checked, 30, "expected to lint at least 30 example YAML files")
}

func lintExampleIfSolution(t *testing.T, reg *provider.Registry, raw []byte, fpath, relSlash string) bool {
	t.Helper()
	// Non-solution YAML files in examples/ (e.g. test suites or raw data) fail composition and are skipped.
	sol, err := LoadComposedFromBytes(raw, fpath)
	if err != nil || (!sol.Spec.HasResolvers() && !sol.Spec.HasWorkflow()) {
		return false
	}
	res := Solution(sol, fpath, reg)
	for _, f := range res.Findings {
		assert.NotEqualf(t, preferParameterDefaultRule, f.RuleName,
			"example %s emitted %s at %s: %s", relSlash, preferParameterDefaultRule, f.Location, f.Message)
	}
	return true
}

func newParameterExecutionRegistry(t *testing.T) *provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(parameterprovider.NewParameterProvider()))
	require.NoError(t, reg.Register(staticprovider.New()))
	require.NoError(t, reg.Register(celprovider.NewCelProvider()))
	return reg
}

func executeSolutionResolvers(t *testing.T, reg *provider.Registry, raw []byte, params map[string]any) (map[string]any, error) {
	t.Helper()
	sol, err := LoadComposedFromBytes(raw, "solution.yaml")
	require.NoError(t, err)
	exec := resolver.NewExecutor(reg)
	ctx, execErr := exec.Execute(context.Background(), sol.Spec.ResolversToSlice(), params)
	if execErr != nil {
		return nil, execErr
	}
	rctx, ok := resolver.FromContext(ctx)
	require.True(t, ok)
	return rctx.ToMap(), nil
}

func TestFixPreferParameterDefault_RuntimeExecutionSemantics(t *testing.T) {
	t.Parallel()
	reg := newParameterExecutionRegistry(t)

	t.Run("preserves omitted-parameter values and numeric kinds across explicit parameter types", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: exec-parity
spec:
  resolvers:
    strVal:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: strVal
              type: string
          - provider: static
            inputs:
              value: "0042"
    rawVal:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: rawVal
              type: raw
          - provider: static
            inputs:
              value: 19
    intVal:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: intVal
              type: int
          - provider: static
            inputs:
              value: 8080
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self + 1"
    floatVal:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: floatVal
              type: float
          - provider: static
            inputs:
              value: 2.5
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self + 0.25"
    boolVal:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: boolVal
              type: bool
          - provider: static
            inputs:
              value: true
    jsonVal:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: jsonVal
              type: json
          - provider: static
            inputs:
              value:
                enabled: true
                retries: 3
    csvVal:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: csvVal
              type: csv
          - provider: static
            inputs:
              value: [alpha, beta]
`)
		beforeOut, err := executeSolutionResolvers(t, reg, raw, nil)
		require.NoError(t, err)

		plan, err := ComputeFixPlan(raw, "solution.yaml", reg)
		require.NoError(t, err)
		require.True(t, plan.Changed)
		assert.Equal(t, 7, plan.AppliedCount())

		afterOut, err := executeSolutionResolvers(t, reg, plan.NewContent, nil)
		require.NoError(t, err)

		for _, key := range []string{"strVal", "rawVal", "intVal", "floatVal", "boolVal", "jsonVal", "csvVal"} {
			assert.Equal(t, beforeOut[key], afterOut[key], "mismatch for resolver %s", key)
		}
		assert.Equal(t, int64(8081), afterOut["intVal"])
		assert.Equal(t, 2.75, afterOut["floatVal"])
	})

	t.Run("skips numeric defaults whose kind or precision would change under coercion", func(t *testing.T) {
		t.Parallel()
		raw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: numeric-precision-guard
spec:
  resolvers:
    largeExactInt:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: exactId
              type: float
          - provider: static
            inputs:
              value: 9007199254740993
    floatTransformKind:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: ratio
              type: int
          - provider: static
            inputs:
              value: 2.0
      transform:
        with:
          - provider: cel
            inputs:
              expression: "__self + 0.5"
`)
		plan, err := ComputeFixPlan(raw, "solution.yaml", reg)
		require.NoError(t, err)
		assert.False(t, plan.Changed)
		assert.Empty(t, plan.Outcomes)

		out, err := executeSolutionResolvers(t, reg, raw, nil)
		require.NoError(t, err)
		assert.EqualValues(t, int64(9007199254740993), out["largeExactInt"])
		_, isFloat := out["largeExactInt"].(float64)
		assert.False(t, isFloat, "expected integer kind to be preserved without float64 rounding")
		assert.Equal(t, 2.5, out["floatTransformKind"])
	})

	t.Run("surfaces invalid supplied CLI values after rewrite while preserving explicit continueOnError or ignored fallbacks", func(t *testing.T) {
		t.Parallel()
		rewritable := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: invalid-input-fail-fast
spec:
  resolvers:
    port:
      type: int
      resolve:
        with:
          - provider: parameter
            inputs:
              key: port
          - provider: static
            inputs:
              value: 8080
    payload:
      type: any
      resolve:
        with:
          - provider: parameter
            inputs:
              key: payload
          - provider: static
            inputs:
              value: default-payload
`)
		plan, err := ComputeFixPlan(rewritable, "solution.yaml", reg)
		require.NoError(t, err)
		require.True(t, plan.Changed)
		assert.Equal(t, 2, plan.AppliedCount())

		omittedOut, err := executeSolutionResolvers(t, reg, plan.NewContent, nil)
		require.NoError(t, err)
		assert.Equal(t, 8080, omittedOut["port"])
		assert.Equal(t, "default-payload", omittedOut["payload"])

		_, err = executeSolutionResolvers(t, reg, plan.NewContent, map[string]any{"port": "invalid"})
		require.Error(t, err)
		assert.ErrorContains(t, err, `cannot parse "invalid" as int`)

		missingPath := filepath.Join(t.TempDir(), "missing.txt")
		_, err = executeSolutionResolvers(t, reg, plan.NewContent, map[string]any{"payload": "file://" + missingPath})
		require.Error(t, err)
		assert.ErrorContains(t, err, "failed to read file")

		preservedRecovery := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: explicit-error-recovery
spec:
  resolvers:
    portWithCondition:
      type: int
      resolve:
        with:
          - provider: parameter
            continueOnError: "__error != ''"
            inputs:
              key: port
          - provider: static
            inputs:
              value: 8080
    suppressedFallback:
      type: any
      resolve:
        with:
          # scafctl-lint-ignore: prefer-parameter-default
          - provider: parameter
            inputs:
              key: payload
          - provider: static
            inputs:
              value: fallback-payload
`)
		recoveryPlan, err := ComputeFixPlan(preservedRecovery, "solution.yaml", reg)
		require.NoError(t, err)
		assert.False(t, recoveryPlan.Changed)

		recoveredOut, err := executeSolutionResolvers(t, reg, preservedRecovery, map[string]any{
			"port":    "invalid",
			"payload": "file://" + missingPath,
		})
		require.NoError(t, err)
		assert.Equal(t, 8080, recoveredOut["portWithCondition"])
		assert.Equal(t, "fallback-payload", recoveredOut["suppressedFallback"])
	})
}

func BenchmarkLintPreferParameterDefault(b *testing.B) {
	raw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bench-param-default
spec:
  resolvers:
    region:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
          - provider: static
            inputs:
              value: us-east-1
`)
	sol, err := LoadComposedFromBytes(raw, "bench.yaml")
	if err != nil {
		b.Fatal(err)
	}
	reg := provider.NewRegistry()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = Solution(sol, "bench.yaml", reg)
	}
}
