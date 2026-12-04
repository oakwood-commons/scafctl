// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/parameterprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/solutionprovider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func newSolutionLintRegistry(t testing.TB) *provider.Registry {
	t.Helper()
	reg := provider.NewRegistry()
	require.NoError(t, reg.Register(solutionprovider.New()))
	require.NoError(t, reg.Register(parameterprovider.NewParameterProvider()))
	require.NoError(t, reg.Register(newFakeProvider("static", nil)))
	require.NoError(t, reg.Register(newFakeProvider("cel", nil)))
	require.NoError(t, reg.Register(newFakeProvider("exec", nil)))
	return reg
}

func writeTestYAML(t testing.TB, path, content string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o600))
}

func loadLenientLocalSolution(t testing.TB, path string) *solution.Solution {
	t.Helper()
	c, err := source.Classify(path)
	require.NoError(t, err)
	ms, err := load.NewFileLoader(load.WithLenient()).Load(context.Background(), c)
	require.NoError(t, err)
	return ms.Solution
}

// childDependencyYAML declares the sub-solution alias "child" for ./child.yaml.
// It is appended to parent solutions that do not declare other bundle fields.
const childDependencyYAML = `bundle:
  solutions:
    - name: child
      source:
        path: ./child.yaml
`

func findingsByRule(res *Result, rule string) []*Finding {
	var out []*Finding
	for _, f := range res.Findings {
		if f.RuleName == rule {
			out = append(out, f)
		}
	}
	return out
}

func TestLintChildSolutions_LocalContractValidation(t *testing.T) {
	t.Parallel()

	const childYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: deploy-child
  version: 1.0.0
  description: Reusable deployment child solution
spec:
  resolvers:
    clusterName:
      type: string
      description: Target cluster name
      resolve:
        with:
          - provider: parameter
            inputs:
              key: clusterName
    environment:
      type: string
      description: Deployment environment
      resolve:
        with:
          - provider: parameter
            inputs:
              keys: [env, environment]
              default: staging
    conditionalSecret:
      type: string
      description: Conditional parameter that only runs in prod
      when:
        expr: '_.environment == "prod"'
      resolve:
        with:
          - provider: parameter
            inputs:
              key: prodToken
    staticBanner:
      type: string
      description: Resolver with no required parameter
      resolve:
        with:
          - provider: static
            inputs:
              value: ready
    buildOnlyParam:
      type: string
      description: Required parameter consumed only by build action
      resolve:
        with:
          - provider: parameter
            inputs:
              key: buildTarget
  workflow:
    actions:
      build:
        description: Build artifacts
        provider: exec
        inputs:
          command: echo
          args:
            - rslvr: buildOnlyParam
      deploy:
        description: Deploy to cluster
        explicit: true
        alias: d
        provider: exec
        inputs:
          command: echo
          args:
            - rslvr: clusterName
    finally:
      cleanup:
        description: Cleanup temp resources
        provider: exec
        inputs:
          command: echo
`

	tests := []struct {
		name          string
		parentYAML    string
		wantMissing   int
		wantUnknown   int
		wantBadTarget int
		wantUnres     int
		check         func(t *testing.T, res *Result)
	}{
		{
			name: "valid action targeting explicit alias scopes out unselected buildOnlyParam",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: valid-parent
  version: 1.0.0
spec:
  resolvers:
    targetCluster:
      description: Cluster name
      resolve:
        with:
          - provider: static
            inputs:
              value: prod-us-east-1
  workflow:
    actions:
      deployCluster:
        description: Run child deploy via alias
        provider: solution
        inputs:
          source: child
          actions:
            - d
          inputs:
            clusterName:
              rslvr: targetCluster
            environment: prod
`,
		},
		{
			name: "valid selective resolver scopes out required parameters of unselected resolvers",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: selective-resolver-parent
  version: 1.0.0
spec:
  resolvers:
    banner:
      description: Read only staticBanner from child
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
              resolvers:
                - staticBanner
`,
		},
		{
			name: "missing required parameters when inputs.inputs is omitted",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: missing-inputs-parent
  version: 1.0.0
spec:
  resolvers:
    childOut:
      description: Calls child without inputs
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
`,
			wantMissing: 2, // buildTarget + clusterName (conditional prodToken is not flagged)
			check: func(t *testing.T, res *Result) {
				missing := findingsByRule(res, ruleSolutionInputMissing)
				require.Len(t, missing, 2)
				assert.Equal(t, SeverityError, missing[0].Severity)
				assert.Equal(t, "resolvers.childOut.resolve.with[0].inputs", missing[0].Location)
				assert.Contains(t, missing[0].Message, "buildTarget")
				assert.Contains(t, missing[1].Message, "clusterName")
			},
		},
		{
			name: "unknown input key in literal map with dynamic values and missing required key",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: unknown-input-parent
  version: 1.0.0
spec:
  resolvers:
    envVal:
      description: Environment value
      resolve:
        with:
          - provider: static
            inputs:
              value: prod
    childOut:
      description: Passes unknown key and omits clusterName
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
              resolvers:
                - clusterName
              inputs:
                env:
                  rslvr: envVal
                typoParam: oops
`,
			wantMissing: 1,
			wantUnknown: 1,
			check: func(t *testing.T, res *Result) {
				unk := findingsByRule(res, ruleSolutionInputUnknown)
				require.Len(t, unk, 1)
				assert.Equal(t, SeverityWarning, unk[0].Severity)
				assert.Equal(t, "resolvers.childOut.resolve.with[0].inputs.inputs.typoParam", unk[0].Location)
				assert.Greater(t, unk[0].Line, 0)
				assert.Contains(t, unk[0].Suggestion, "clusterName")

				missing := findingsByRule(res, ruleSolutionInputMissing)
				require.Len(t, missing, 1)
				assert.Equal(t, "resolvers.childOut.resolve.with[0].inputs.inputs", missing[0].Location)
				assert.Contains(t, missing[0].Message, "clusterName")
			},
		},
		{
			name: "unknown target actions and resolvers across workflow actions and finally",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: unknown-targets-parent
  version: 1.0.0
spec:
  workflow:
    actions:
      runMain:
        description: Targets unknown action and finally-only name
        provider: solution
        inputs:
          source: child
          actions:
            - nonexistentAction
            - cleanup
          inputs:
            clusterName: c1
            buildTarget: t1
    finally:
      runTeardown:
        description: Targets unknown resolver in finally
        provider: solution
        inputs:
          source: child
          resolvers:
            - nonexistentResolver
          inputs:
            clusterName: c1
            buildTarget: t1
`,
			wantBadTarget: 3,
			check: func(t *testing.T, res *Result) {
				targets := findingsByRule(res, ruleSolutionTargetUnknown)
				require.Len(t, targets, 3)
				for _, f := range targets {
					assert.Equal(t, SeverityError, f.Severity)
				}
				assert.Equal(t, "workflow.actions.runMain.inputs.actions[0]", targets[0].Location)
				assert.Contains(t, targets[0].Suggestion, "deploy (alias: d)")
				assert.Equal(t, "workflow.actions.runMain.inputs.actions[1]", targets[1].Location)
				assert.Equal(t, "workflow.finally.runTeardown.inputs.resolvers[0]", targets[2].Location)
			},
		},
		{
			name: "transform and validate solution steps are inspected",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: transform-validate-parent
  version: 1.0.0
spec:
  resolvers:
    checked:
      description: Uses solution provider in transform and validate
      resolve:
        with:
          - provider: static
            inputs:
              value: seed
      transform:
        with:
          - provider: solution
            inputs:
              source: child
              resolvers:
                - badResolver
              inputs:
                badTransformKey: 1
      validate:
        with:
          - provider: solution
            inputs:
              source: child
              resolvers:
                - staticBanner
              inputs:
                badValidateKey: 2
`,
			wantUnknown:   2,
			wantBadTarget: 1,
		},
		{
			name: "propagateErrors false downgrades missing input and unknown target to warnings",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: soft-error-parent
  version: 1.0.0
spec:
  workflow:
    actions:
      softMissing:
        description: Envelope-only error handling for missing input
        provider: solution
        inputs:
          source: child
          propagateErrors: false
          actions:
            - d
      softBadTarget:
        description: Envelope-only error handling for mixed valid and unknown action target
        provider: solution
        inputs:
          source: child
          propagateErrors: false
          actions:
            - d
            - missingAction
`,
			wantMissing:   1,
			wantBadTarget: 1,
			check: func(t *testing.T, res *Result) {
				assert.Equal(t, 0, res.ErrorCount)
				targets := findingsByRule(res, ruleSolutionTargetUnknown)
				require.Len(t, targets, 1)
				assert.Equal(t, SeverityWarning, targets[0].Severity)
				missing := findingsByRule(res, ruleSolutionInputMissing)
				require.Len(t, missing, 1)
				assert.Equal(t, SeverityWarning, missing[0].Severity)
				assert.Contains(t, missing[0].Message, "clusterName")
				assert.Equal(t, "workflow.actions.softMissing.inputs", missing[0].Location)
			},
		},
		{
			name: "dynamic source and whole-map dynamic inputs are skipped cleanly",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dynamic-skip-parent
  version: 1.0.0
spec:
  resolvers:
    childPath:
      description: Dynamic path
      resolve:
        with:
          - provider: static
            inputs:
              value: child
    dynMap:
      description: Dynamic inputs map
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "{'clusterName': 'c1', 'buildTarget': 'b1'}"
    fromDynamicSource:
      description: Dynamic source skipped completely
      resolve:
        with:
          - provider: solution
            inputs:
              source:
                rslvr: childPath
    fromDynamicInputs:
      description: Whole-map dynamic inputs skips missing and unknown input rules
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
              inputs:
                rslvr: dynMap
`,
		},
	}

	reg := newSolutionLintRegistry(t)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTestYAML(t, filepath.Join(dir, "child.yaml"), childYAML)
			parentPath := filepath.Join(dir, "solution.yaml")
			writeTestYAML(t, parentPath, tc.parentYAML+childDependencyYAML)

			sol := loadLenientLocalSolution(t, parentPath)
			res := Solution(sol, parentPath, reg)

			assert.Len(t, findingsByRule(res, ruleSolutionInputMissing), tc.wantMissing, "missing findings")
			assert.Len(t, findingsByRule(res, ruleSolutionInputUnknown), tc.wantUnknown, "unknown findings")
			assert.Len(t, findingsByRule(res, ruleSolutionTargetUnknown), tc.wantBadTarget, "target findings")
			assert.Len(t, findingsByRule(res, ruleSolutionSourceUnresolved), tc.wantUnres, "unresolved findings")
			if tc.check != nil {
				tc.check(t, res)
			}
		})
	}
}

func TestLintChildSolutions_WildcardAndMapModeParameters(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTestYAML(t, filepath.Join(dir, "all-params-child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: all-params-child
  version: 1.0.0
spec:
  resolvers:
    everything:
      description: Reads all supplied parameters
      resolve:
        with:
          - provider: parameter
            inputs:
              all: true
`)
	writeTestYAML(t, filepath.Join(dir, "map-keys-child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: map-keys-child
  version: 1.0.0
spec:
  resolvers:
    subset:
      description: Reads named map keys optionally
      resolve:
        with:
          - provider: parameter
            inputs:
              keys: [alpha, beta]
              as: map
`)

	parentPath := filepath.Join(dir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: wildcard-parent
  version: 1.0.0
bundle:
  solutions:
    - name: all-params
      source:
        path: ./all-params-child.yaml
    - name: map-keys
      source:
        path: ./map-keys-child.yaml
spec:
  resolvers:
    callAll:
      description: Arbitrary keys allowed when child uses all true
      resolve:
        with:
          - provider: solution
            inputs:
              source: all-params
              inputs:
                arbitraryKey: value
    callMapKeys:
      description: Map-mode keys are optional and declared
      resolve:
        with:
          - provider: solution
            inputs:
              source: map-keys
              inputs:
                beta: ok
                unexpectedKey: warn-me
`)

	sol := loadLenientLocalSolution(t, parentPath)
	res := Solution(sol, parentPath, newSolutionLintRegistry(t))

	assert.Empty(t, findingsByRule(res, ruleSolutionInputMissing))
	unk := findingsByRule(res, ruleSolutionInputUnknown)
	require.Len(t, unk, 1)
	assert.Contains(t, unk[0].Message, "unexpectedKey")
}

func TestLintChildSolutions_OfflineContainmentAndUnresolvedSources(t *testing.T) {
	t.Parallel()

	outerDir := t.TempDir()
	outsideFile := filepath.Join(outerDir, "outside.yaml")
	writeTestYAML(t, outsideFile, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: outside-child
  version: 1.0.0
spec:
  resolvers:
    secretParam:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: secretParam
`)

	parentDir := filepath.Join(outerDir, "project")
	require.NoError(t, os.MkdirAll(parentDir, 0o700))
	symlinkPath := filepath.Join(parentDir, "escaped-link.yaml")
	require.NoError(t, os.Symlink(outsideFile, symlinkPath))

	parentPath := filepath.Join(parentDir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: containment-parent
  version: 1.0.0
bundle:
  solutions:
    - name: missing-local
      source:
        path: ./does-not-exist.yaml
    - name: escaped-relative
      source:
        path: ../outside.yaml
    - name: escaped-symlink
      source:
        path: ./escaped-link.yaml
    - name: unpulled
      version: 1.0.0
      source:
        registry: ghcr.io/example
spec:
  resolvers:
    missingLocal:
      description: Missing local file
      resolve:
        with:
          - provider: solution
            inputs:
              source: missing-local
              inputs:
                notChecked: true
    escapedRelative:
      description: Traversal above parent directory
      resolve:
        with:
          - provider: solution
            inputs:
              source: escaped-relative
    escapedSymlink:
      description: Symlink escaping parent directory
      resolve:
        with:
          - provider: solution
            inputs:
              source: escaped-symlink
    unpulled:
      description: Registry child absent from the local catalog
      resolve:
        with:
          - provider: solution
            inputs:
              source: unpulled
    oldPath:
      description: Removed inline path form
      resolve:
        with:
          - provider: solution
            inputs:
              source: ./child.yaml
    oldURL:
      description: Removed URL form
      resolve:
        with:
          - provider: solution
            inputs:
              source: https://example.com/solution.yaml
    oldRemote:
      description: Removed registry reference form
      resolve:
        with:
          - provider: solution
            inputs:
              source: ghcr.io/example/unpulled-child@1.0.0
    undeclared:
      description: Alias missing from bundle.solutions
      resolve:
        with:
          - provider: solution
            inputs:
              source: nobody
`)

	ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: "isolatedcli"})
	sol := loadLenientLocalSolution(t, parentPath)
	res := SolutionWithContext(ctx, sol, parentPath, newSolutionLintRegistry(t))

	invalid := findingsByRule(res, ruleInvalidSolutionDependency)
	require.Len(t, invalid, 3)
	for i, f := range invalid {
		assert.Equal(t, SeverityError, f.Severity)
		assert.Equal(t, fmt.Sprintf("bundle.solutions[%d]", i), f.Location)
	}

	undeclared := findingsByRule(res, ruleUndeclaredSolutionDependency)
	require.Len(t, undeclared, 4)
	locations := make([]string, 0, len(undeclared))
	for _, f := range undeclared {
		assert.Equal(t, SeverityError, f.Severity)
		assert.NotEmpty(t, f.Suggestion)
		locations = append(locations, f.Location)
	}
	assert.ElementsMatch(t, []string{
		"resolvers.oldPath.resolve.with[0].inputs.source",
		"resolvers.oldURL.resolve.with[0].inputs.source",
		"resolvers.oldRemote.resolve.with[0].inputs.source",
		"resolvers.undeclared.resolve.with[0].inputs.source",
	}, locations)

	unresolved := findingsByRule(res, ruleSolutionSourceUnresolved)
	require.Len(t, unresolved, 1)
	assert.Equal(t, SeverityInfo, unresolved[0].Severity)
	assert.Equal(t, "resolvers.unpulled.resolve.with[0].inputs.source", unresolved[0].Location)
	assert.Contains(t, unresolved[0].Suggestion, "isolatedcli lock update")

	// Broken declarations are not checked against a child.
	assert.Empty(t, findingsByRule(res, ruleSolutionInputUnknown))
	assert.Empty(t, findingsByRule(res, ruleUnusedSolutionDependency))
}

func TestLintChildSolutions_DependencyRules(t *testing.T) {
	t.Parallel()

	const leafChildYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: leaf
  version: 1.0.0
spec:
  resolvers:
    region:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
              default: us-east-1
`
	const nestingChildYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: nesting
  version: 1.0.0
bundle:
  solutions:
    - name: leaf
      source:
        path: ./leaf.yaml
spec:
  resolvers:
    inner:
      resolve:
        with:
          - provider: solution
            inputs:
              source: leaf
`

	tests := []struct {
		name       string
		parentYAML string
		check      func(t *testing.T, res *Result)
	}{
		{
			name: "path child that runs sub-solutions is invalid and skipped",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: nesting-parent
  version: 1.0.0
bundle:
  solutions:
    - name: nesting
      source:
        path: ./nesting.yaml
spec:
  resolvers:
    out:
      resolve:
        with:
          - provider: solution
            inputs:
              source: nesting
              inputs:
                notChecked: true
`,
			check: func(t *testing.T, res *Result) {
				invalid := findingsByRule(res, ruleInvalidSolutionDependency)
				require.Len(t, invalid, 1)
				assert.Equal(t, "bundle.solutions[0]", invalid[0].Location)
				assert.Contains(t, invalid[0].Suggestion, "source.registry")
				assert.Empty(t, findingsByRule(res, ruleSolutionInputUnknown))
			},
		},
		{
			name: "unused declaration warns",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: unused-parent
  version: 1.0.0
bundle:
  solutions:
    - name: leaf
      source:
        path: ./leaf.yaml
    - name: spare
      source:
        path: ./leaf.yaml
spec:
  resolvers:
    out:
      resolve:
        with:
          - provider: solution
            inputs:
              source: leaf
`,
			check: func(t *testing.T, res *Result) {
				unused := findingsByRule(res, ruleUnusedSolutionDependency)
				require.Len(t, unused, 1)
				assert.Equal(t, SeverityWarning, unused[0].Severity)
				assert.Equal(t, "bundle.solutions[1]", unused[0].Location)
				assert.Contains(t, unused[0].Message, `"spare"`)
				assert.Empty(t, findingsByRule(res, ruleInvalidSolutionDependency))
			},
		},
		{
			name: "dynamic source suppresses unused warnings",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dynamic-parent
  version: 1.0.0
bundle:
  solutions:
    - name: leaf
      source:
        path: ./leaf.yaml
spec:
  resolvers:
    which:
      resolve:
        with:
          - provider: static
            inputs:
              value: leaf
    out:
      resolve:
        with:
          - provider: solution
            inputs:
              source:
                rslvr: which
`,
			check: func(t *testing.T, res *Result) {
				assert.Empty(t, findingsByRule(res, ruleUnusedSolutionDependency))
			},
		},
		{
			name: "duplicate alias is invalid",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: duplicate-parent
  version: 1.0.0
bundle:
  solutions:
    - name: leaf
      source:
        path: ./leaf.yaml
    - name: leaf
      source:
        path: ./leaf.yaml
spec:
  resolvers:
    out:
      resolve:
        with:
          - provider: solution
            inputs:
              source: leaf
`,
			check: func(t *testing.T, res *Result) {
				invalid := findingsByRule(res, ruleInvalidSolutionDependency)
				require.Len(t, invalid, 1)
				assert.Equal(t, "bundle.solutions[1]", invalid[0].Location)
			},
		},
		{
			name: "built dependency warns about portability",
			parentYAML: `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: built-parent
  version: 1.0.0
bundle:
  solutions:
    - name: deploy
      version: ^1.0.0
      source:
        built: true
spec:
  resolvers:
    out:
      resolve:
        with:
          - provider: solution
            inputs:
              source: deploy
`,
			check: func(t *testing.T, res *Result) {
				built := findingsByRule(res, ruleBuiltSolutionDependency)
				require.Len(t, built, 1)
				assert.Equal(t, SeverityWarning, built[0].Severity)
				assert.Equal(t, "bundle.solutions[0]", built[0].Location)
				assert.Contains(t, built[0].Suggestion, "mycli package solution")
				assert.NotContains(t, built[0].Suggestion, settings.CliBinaryName+" ")
			},
		},
	}

	ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: "mycli"})
	reg := newSolutionLintRegistry(t)
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			writeTestYAML(t, filepath.Join(dir, "leaf.yaml"), leafChildYAML)
			writeTestYAML(t, filepath.Join(dir, "nesting.yaml"), nestingChildYAML)
			parentPath := filepath.Join(dir, "solution.yaml")
			writeTestYAML(t, parentPath, tc.parentYAML)

			sol := loadLenientLocalSolution(t, parentPath)
			tc.check(t, SolutionWithContext(ctx, sol, parentPath, reg))
		})
	}
}

func BenchmarkLintSolutionDependencies(b *testing.B) {
	dir := b.TempDir()
	writeTestYAML(b, filepath.Join(dir, "child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child
  version: 1.0.0
spec:
  resolvers:
    value:
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
`)
	parentPath := filepath.Join(dir, "solution.yaml")
	writeTestYAML(b, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent
  version: 1.0.0
spec:
  resolvers:
    out:
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
`+childDependencyYAML)
	sol := loadLenientLocalSolution(b, parentPath)
	ctx := context.Background()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		analyzer := newChildSolutionAnalyzer(ctx, sol, parentPath, nil)
		_ = analyzer.lintSolutionDependencies(sol, &Result{})
		analyzer.close()
	}
}

func TestLintChildSolutions_LocalCatalogAndEmbedderBinaryName(t *testing.T) {
	// Not parallel: uses t.Setenv for XDG_DATA_HOME isolation.
	xdgData := t.TempDir()
	t.Setenv(paths.EnvDataHome, xdgData)

	const customBinary = "mycli"
	ctx := settings.IntoContext(context.Background(), &settings.Run{BinaryName: customBinary})

	catDir := filepath.Join(xdgData, customBinary, paths.CatalogDirName)
	require.NoError(t, os.MkdirAll(catDir, 0o700))
	localCat, err := catalog.NewLocalCatalogAt(catDir, logr.Discard())
	require.NoError(t, err)

	// Store a bundled, composed child solution in mycli's local catalog.
	const catalogChildYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: catalog-deploy
  version: 2.0.0
compose:
  - ./parts/resolvers.yaml
spec:
  workflow:
    actions:
      rollout:
        description: Roll out service
        provider: exec
        inputs:
          command: echo
          args:
            - rslvr: serviceName
`
	const composedPartYAML = `spec:
  resolvers:
    serviceName:
      type: string
      description: Service name from composed partial
      resolve:
        with:
          - provider: parameter
            inputs:
              key: serviceName
`

	srcDir := t.TempDir()
	partPath := filepath.Join(srcDir, "parts", "resolvers.yaml")
	writeTestYAML(t, partPath, composedPartYAML)
	snap, err := bundler.ReadFileSnapshot(srcDir, []bundler.FileEntry{{RelPath: "parts/resolvers.yaml"}})
	require.NoError(t, err)
	bundleTar, _, err := bundler.CreateBundleTar(snap, nil)
	require.NoError(t, err)

	ref := catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "catalog-deploy",
		Version: semver.MustParse("2.0.0"),
	}
	_, err = localCat.Store(ctx, ref, []byte(catalogChildYAML), bundleTar, nil, true)
	require.NoError(t, err)

	parentDir := t.TempDir()
	parentPath := filepath.Join(parentDir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: catalog-consumer
  version: 1.0.0
bundle:
  solutions:
    - name: catalog-deploy
      version: ^2.0.0
    - name: missing-sol
      version: 1.0.0
spec:
  workflow:
    actions:
      validCatalogCall:
        description: Resolves catalog-deploy 2.0.0 from mycli local catalog
        provider: solution
        inputs:
          source: catalog-deploy
          actions:
            - rollout
          inputs:
            serviceName: billing-api
      invalidCatalogCall:
        description: Missing serviceName and unknown key on valid action
        provider: solution
        inputs:
          source: catalog-deploy
          actions:
            - rollout
          inputs:
            wrongParam: x
      badActionCatalogCall:
        description: Mixed valid and unknown action aborts before missing-input check
        provider: solution
        inputs:
          source: catalog-deploy
          actions:
            - rollout
            - badAction
      missingCatalogCall:
        description: Unbuilt catalog ref emits embedder-aware suggestion
        provider: solution
        inputs:
          source: missing-sol
`)

	sol := loadLenientLocalSolution(t, parentPath)
	res := SolutionWithContext(ctx, sol, parentPath, newSolutionLintRegistry(t))

	missing := findingsByRule(res, ruleSolutionInputMissing)
	require.Len(t, missing, 1)
	assert.Contains(t, missing[0].Message, "serviceName")
	assert.Equal(t, "workflow.actions.invalidCatalogCall.inputs.inputs", missing[0].Location)

	unknown := findingsByRule(res, ruleSolutionInputUnknown)
	require.Len(t, unknown, 1)
	assert.Contains(t, unknown[0].Message, "wrongParam")

	badTarget := findingsByRule(res, ruleSolutionTargetUnknown)
	require.Len(t, badTarget, 1)
	assert.Contains(t, badTarget[0].Message, "badAction")

	unresolved := findingsByRule(res, ruleSolutionSourceUnresolved)
	require.Len(t, unresolved, 1)
	assert.Contains(t, unresolved[0].Suggestion, "mycli lock update")
	assert.Contains(t, unresolved[0].Suggestion, "mycli catalog pull")
	assert.NotContains(t, unresolved[0].Suggestion, settings.CliBinaryName)
}

func TestLintChildSolutions_SuppressionAndPluginDefaults(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTestYAML(t, filepath.Join(dir, "child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: default-child
  version: 1.0.0
spec:
  calls:
    readParam:
      provider: parameter
      args:
        paramKey:
          type: string
      inputs:
        key:
          expr: _.args.paramKey
  resolvers:
    fallbackChain:
      description: Multi-step parameter fallback chain ending in guaranteed static fallback
      resolve:
        with:
          - provider: parameter
            continueOnError: true
            inputs:
              key: primaryKey
          - provider: parameter
            continueOnError: true
            inputs:
              key: secondaryAlias
          - provider: static
            inputs:
              value: safe-default
    requiredWithAlias:
      description: Multi-step required parameter chain with no fallback
      resolve:
        with:
          - call: readParam
            continueOnError: true
            args:
              paramKey: reqPrimary
          - provider: parameter
            inputs:
              key: reqAlias
`)

	writeTestYAML(t, filepath.Join(dir, "plugin-default-child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: plugin-default-child
  version: 1.0.0
bundle:
  plugins:
    - name: parameter
      kind: provider
      defaults:
        default: us-east-1
spec:
  resolvers:
    region:
      description: Target region backed by child plugin default
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
`)

	writeTestYAML(t, filepath.Join(dir, "bare-child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bare-child
  version: 1.0.0
spec:
  resolvers:
    constVal:
      description: Constant non-parameter resolver
      resolve:
        with:
          - provider: static
            inputs:
              value: ok
`)

	parentPath := filepath.Join(dir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: defaults-and-suppress
  version: 1.0.0
bundle:
  plugins:
    - name: solution
      kind: provider
      defaults:
        source: child
  solutions:
    - name: child
      source:
        path: ./child.yaml
    - name: plugin-default-child
      source:
        path: ./plugin-default-child.yaml
    - name: bare-child
      source:
        path: ./bare-child.yaml
spec:
  resolvers:
    suppressedUnknown:
      description: Uses parent plugin default source and suppresses solution-input-unknown inline
      resolve:
        with:
          - provider: solution
            inputs:
              inputs:
                reqAlias: satisfied-via-secondary-key
                # scafctl-lint-ignore: solution-input-unknown
                extraKey: ignored
    childPluginDefaultSatisfied:
      description: Child parameter resolver inherits default from child bundle.plugins
      resolve:
        with:
          - provider: solution
            inputs:
              source: plugin-default-child
    missingChainKey:
      description: Omits both reqPrimary and reqAlias so multi-candidate suggestion fires
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
    secretAndTokenRefs:
      description: Secret and token ValueRefs skip or preserve literal key checks without leaking names
      resolve:
        with:
          - provider: solution
            inputs:
              source:
                scrt: private-child-source
          - provider: solution
            inputs:
              source: bare-child
              inputs:
                scrt: whole-map-secret
          - provider: solution
            inputs:
              source: bare-child
              inputs:
                unexpectedSecretInput:
                  tkn:
                    handler: github
  workflow:
    actions:
      targetWorkflowlessChild:
        description: Targets an action on a workflow-less child solution
        provider: solution
        inputs:
          source: bare-child
          actions:
            - deployNow
`)

	sol := loadLenientLocalSolution(t, parentPath)
	res := Solution(sol, parentPath, newSolutionLintRegistry(t))

	unknown := findingsByRule(res, ruleSolutionInputUnknown)
	require.Len(t, unknown, 1)
	assert.Contains(t, unknown[0].Message, "unexpectedSecretInput")
	assert.Contains(t, unknown[0].Suggestion, "child declares no parameters")
	assert.NotContains(t, unknown[0].Message, "github")
	assert.NotContains(t, unknown[0].Message, "private-child-source")
	assert.NotContains(t, unknown[0].Message, "whole-map-secret")

	missing := findingsByRule(res, ruleSolutionInputMissing)
	require.Len(t, missing, 1)
	assert.Contains(t, missing[0].Message, "reqPrimary")
	assert.Contains(t, missing[0].Suggestion, "reqAlias")

	badTarget := findingsByRule(res, ruleSolutionTargetUnknown)
	require.Len(t, badTarget, 1)
	assert.Contains(t, badTarget[0].Message, "child defines no workflow actions")

	assert.Empty(t, findingsByRule(res, "unused-suppression"))
}

func TestLintChildSolutions_ReadOnlyCatalogAndInMemoryGlobCompose(t *testing.T) {
	// Not parallel: mutates XDG_DATA_HOME and working directory to prove zero host FS leakage.
	baseTmp := t.TempDir()

	// 1. Non-existent XDG_DATA_HOME must not be created.
	missingDataHome := filepath.Join(baseTmp, "missing-xdg")
	t.Setenv(paths.EnvDataHome, missingDataHome)

	parentDir := t.TempDir()
	parentPath := filepath.Join(parentDir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: catalog-readonly-test
  version: 1.0.0
bundle:
  solutions:
    - name: glob-child
      version: 1.0.0
    - name: remote-glob-child
      version: 1.0.0
      source:
        registry: ghcr.io/example
        artifact: glob-child
    - name: broken-compose
      version: 1.0.0
spec:
  resolvers:
    fromLocalCatalog:
      description: Catalog reference with globbed compose partial
      resolve:
        with:
          - provider: solution
            inputs:
              source: glob-child
              inputs:
                composedParam: ok
    fromUncachedRemote:
      description: Uncached OCI registry reference skipped offline
      resolve:
        with:
          - provider: solution
            inputs:
              source: remote-glob-child
    fromUnbundledCompose:
      description: Catalog child with compose but no bundle tar surfaces unresolved
      resolve:
        with:
          - provider: solution
            inputs:
              source: broken-compose
`)

	sol := loadLenientLocalSolution(t, parentPath)
	reg := newSolutionLintRegistry(t)
	resMissing := Solution(sol, parentPath, reg)
	assert.Len(t, findingsByRule(resMissing, ruleSolutionSourceUnresolved), 3)
	_, statErr := os.Stat(missingDataHome)
	assert.True(t, os.IsNotExist(statErr), "lint must not create missing XDG_DATA_HOME")

	// 2. Existing empty catalog directory must NOT have oci-layout/index.json written into it.
	emptyDataHome := filepath.Join(baseTmp, "empty-xdg")
	emptyCatDir := filepath.Join(emptyDataHome, settings.CliBinaryName, paths.CatalogDirName)
	require.NoError(t, os.MkdirAll(emptyCatDir, 0o700))
	t.Setenv(paths.EnvDataHome, emptyDataHome)

	resEmpty := Solution(sol, parentPath, reg)
	assert.Len(t, findingsByRule(resEmpty, ruleSolutionSourceUnresolved), 3)
	entries, readDirErr := os.ReadDir(emptyCatDir)
	require.NoError(t, readDirErr)
	assert.Empty(t, entries, "lint must not initialize OCI files inside an empty catalog directory")

	// 3. Initialized catalog with glob compose ('parts/*.yaml') resolves strictly from tar in memory,
	//    ignoring decoy files in the process CWD, and flags unbundled compose as unresolved.
	initDataHome := filepath.Join(baseTmp, "init-xdg")
	initCatDir := filepath.Join(initDataHome, settings.CliBinaryName, paths.CatalogDirName)
	require.NoError(t, os.MkdirAll(initCatDir, 0o700))
	t.Setenv(paths.EnvDataHome, initDataHome)

	localCat, err := catalog.NewLocalCatalogAt(initCatDir, logr.Discard())
	require.NoError(t, err)

	srcDir := t.TempDir()
	writeTestYAML(t, filepath.Join(srcDir, "parts", "params.yaml"), `spec:
  resolvers:
    composedParam:
      description: Parameter from globbed tar entry
      resolve:
        with:
          - provider: parameter
            inputs:
              key: composedParam
`)
	snap, err := bundler.ReadFileSnapshot(srcDir, []bundler.FileEntry{{RelPath: "parts/params.yaml"}})
	require.NoError(t, err)
	bundleTar, _, err := bundler.CreateBundleTar(snap, nil)
	require.NoError(t, err)

	const globChildYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: glob-child
  version: 1.0.0
compose:
  - parts/*.yaml
spec: {}
`
	_, err = localCat.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "glob-child",
		Version: semver.MustParse("1.0.0"),
	}, []byte(globChildYAML), bundleTar, nil, true)
	require.NoError(t, err)

	// Store a second catalog artifact that declares compose without a bundle tar.
	_, err = localCat.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "broken-compose",
		Version: semver.MustParse("1.0.0"),
	}, []byte(globChildYAML), nil, nil, true)
	require.NoError(t, err)

	// Switch CWD to a directory containing a decoy parts/decoy.yaml that is NOT in the tar archive.
	decoyCWD := t.TempDir()
	writeTestYAML(t, filepath.Join(decoyCWD, "parts", "decoy.yaml"), `spec:
  resolvers:
    decoyRequired:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: decoyRequired
`)
	t.Chdir(decoyCWD)

	resInit := Solution(sol, parentPath, reg)
	assert.Empty(t, findingsByRule(resInit, ruleSolutionInputMissing))
	assert.Empty(t, findingsByRule(resInit, ruleSolutionInputUnknown))
	unresolved := findingsByRule(resInit, ruleSolutionSourceUnresolved)
	require.Len(t, unresolved, 2) // remote catalog + broken-compose without bundle archive
}

func TestLintChildSolutions_ParentCallAndNullInputs(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTestYAML(t, filepath.Join(dir, "child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: called-child
  version: 1.0.0
spec:
  resolvers:
    envName:
      description: Required deployment environment
      resolve:
        with:
          - provider: parameter
            inputs:
              key: envName
  workflow:
    actions:
      apply:
        description: Apply configuration
        provider: exec
        inputs:
          command: echo
          args:
            - expr: _.envName
`)

	parentPath := filepath.Join(dir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: call-and-null-inputs
  version: 1.0.0
spec:
  calls:
    invokeChild:
      provider: solution
      args:
        targetAction:
          type: string
          default: apply
        childInputs:
          type: object
      inputs:
        source: child
        actions:
          - expr: _.args.targetAction
        inputs:
          expr: _.args.childInputs
  resolvers:
    nullInputsCheck:
      description: Explicit null inputs map still triggers missing required input check
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
              inputs: null
  workflow:
    actions:
      viaCall:
        description: Invokes solution provider via spec.calls with valid default action
        call: invokeChild
        args:
          childInputs:
            wrongKey: dev
      viaCallBadAction:
        description: Invokes solution provider via spec.calls with unknown action
        call: invokeChild
        args:
          targetAction: ghostAction
          childInputs: {}
`+childDependencyYAML)

	sol := loadLenientLocalSolution(t, parentPath)
	res := Solution(sol, parentPath, newSolutionLintRegistry(t))

	missing := findingsByRule(res, ruleSolutionInputMissing)
	require.Len(t, missing, 2)
	assert.Contains(t, missing[0].Message, "envName")
	assert.Contains(t, missing[1].Message, "envName")

	unknown := findingsByRule(res, ruleSolutionInputUnknown)
	require.Len(t, unknown, 1)
	assert.Contains(t, unknown[0].Message, "wrongKey")

	badTarget := findingsByRule(res, ruleSolutionTargetUnknown)
	require.Len(t, badTarget, 1)
	assert.Contains(t, badTarget[0].Message, "ghostAction")
}

func TestLintChildSolutions_LocalComposeContainment(t *testing.T) {
	t.Parallel()

	outerDir := t.TempDir()
	secretOutsideDir := filepath.Join(outerDir, "external-secret-dir")
	writeTestYAML(t, filepath.Join(secretOutsideDir, "leaked.yaml"), `spec:
  resolvers:
    externalSecret:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: externalSecret
`)

	parentDir := filepath.Join(outerDir, "project")
	require.NoError(t, os.MkdirAll(parentDir, 0o700))
	require.NoError(t, os.Symlink(secretOutsideDir, filepath.Join(parentDir, "linked-dir")))

	writeTestYAML(t, filepath.Join(parentDir, "parts", "valid-part.yaml"), `spec:
  resolvers:
    composedKey:
      description: Parameter declared in contained compose fragment
      resolve:
        with:
          - provider: parameter
            inputs:
              key: composedKey
`)
	writeTestYAML(t, filepath.Join(parentDir, "valid-composed-child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: valid-composed-child
  version: 1.0.0
compose:
  - parts/*.yaml
spec: {}
`)
	writeTestYAML(t, filepath.Join(parentDir, "escaping-composed-child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: escaping-composed-child
  version: 1.0.0
compose:
  - linked-dir/*.yaml
spec: {}
`)

	parentPath := filepath.Join(parentDir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: compose-containment-parent
  version: 1.0.0
bundle:
  solutions:
    - name: valid-composed
      source:
        path: ./valid-composed-child.yaml
    - name: escaping-composed
      source:
        path: ./escaping-composed-child.yaml
spec:
  resolvers:
    validCompose:
      description: Contained local compose glob merges and checks composedKey
      resolve:
        with:
          - provider: solution
            inputs:
              source: valid-composed
    escapingCompose:
      description: Symlinked compose directory outside parent root is rejected without leaking external paths
      resolve:
        with:
          - provider: solution
            inputs:
              source: escaping-composed
`)

	sol := loadLenientLocalSolution(t, parentPath)
	res := Solution(sol, parentPath, newSolutionLintRegistry(t))

	missing := findingsByRule(res, ruleSolutionInputMissing)
	require.Len(t, missing, 1)
	assert.Contains(t, missing[0].Message, "composedKey")

	unresolved := findingsByRule(res, ruleSolutionSourceUnresolved)
	require.Len(t, unresolved, 1)
	assert.NotContains(t, unresolved[0].Message, secretOutsideDir)
	assert.NotContains(t, unresolved[0].Message, "leaked.yaml")
	assert.NotContains(t, unresolved[0].Message, "externalSecret")
}

func TestLintChildSolutions_CallDefaultsCoercionAndNoPluginInheritance(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTestYAML(t, filepath.Join(dir, "child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: coerced-call-child
  version: 1.0.0
spec:
  calls:
    paramWithCoercedDefault:
      provider: parameter
      args:
        keyName:
          type: string
          default: 8080
      inputs:
        key:
          expr: _.args.keyName
  resolvers:
    portKey:
      description: Parameter whose key comes from coerced call argument default
      resolve:
        with:
          - call: paramWithCoercedDefault
`)

	parentPath := filepath.Join(dir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: call-isolation-parent
  version: 1.0.0
bundle:
  plugins:
    - name: solution
      kind: provider
      defaults:
        inputs:
          "8080": from-plugin-default
  solutions:
    - name: child
      source:
        path: ./child.yaml
spec:
  calls:
    runChildWithDefaultSource:
      provider: solution
      args:
        childSource:
          type: string
          default: child
      inputs:
        source:
          expr: _.args.childSource
  resolvers:
    viaCall:
      description: Call does not inherit bundle.plugins defaults so 8080 remains missing
      resolve:
        with:
          - call: runChildWithDefaultSource
`)

	sol := loadLenientLocalSolution(t, parentPath)
	res := Solution(sol, parentPath, newSolutionLintRegistry(t))

	missing := findingsByRule(res, ruleSolutionInputMissing)
	require.Len(t, missing, 1)
	assert.Contains(t, missing[0].Message, "8080")
}

func TestLintChildSolutions_ResolverSelectionAndPropagateErrors(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTestYAML(t, filepath.Join(dir, "child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-selection-child
  version: 1.0.0
spec:
  resolvers:
    unselectedDep:
      description: Required parameter on dependency that is not in resolvers allowlist
      resolve:
        with:
          - provider: parameter
            inputs:
              key: depParam
    derived:
      description: Selected resolver referencing unselectedDep
      resolve:
        with:
          - provider: cel
            inputs:
              expression: "_.unselectedDep"
`)

	parentPath := filepath.Join(dir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: resolver-selection-parent
  version: 1.0.0
spec:
  resolvers:
    onlyDerived:
      description: Selecting only derived does not require unselectedDep's parameter
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
              resolvers:
                - derived
    softUnknownResolver:
      description: Unknown resolver remains SeverityError even with propagateErrors false
      resolve:
        with:
          - provider: solution
            inputs:
              source: child
              propagateErrors: false
              resolvers:
                - missingResolver
`+childDependencyYAML)

	sol := loadLenientLocalSolution(t, parentPath)
	res := Solution(sol, parentPath, newSolutionLintRegistry(t))

	assert.Empty(t, findingsByRule(res, ruleSolutionInputMissing))
	badTarget := findingsByRule(res, ruleSolutionTargetUnknown)
	require.Len(t, badTarget, 1)
	assert.Equal(t, SeverityError, badTarget[0].Severity)
	assert.Contains(t, badTarget[0].Message, "missingResolver")
}

func TestLintChildSolutions_BareNameCatalogDefaultOrigin(t *testing.T) {
	originAnnotations := func(remote string) map[string]string {
		// LocalCatalog.Store records origin only from this annotation, as a pull does.
		return map[string]string{catalog.AnnotationSourceCanonical: remote}
	}
	xdgData := t.TempDir()
	xdgConfig := t.TempDir()
	t.Setenv(paths.EnvDataHome, xdgData)
	t.Setenv(paths.EnvConfigHome, xdgConfig)

	catDir := filepath.Join(xdgData, settings.CliBinaryName, paths.CatalogDirName)
	require.NoError(t, os.MkdirAll(catDir, 0o700))
	localCat, err := catalog.NewLocalCatalogAt(catDir, logr.Discard())
	require.NoError(t, err)

	const otherRemoteChild = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: shared-pkg
  version: 1.0.0
spec:
  resolvers:
    wrongRemoteParam:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: wrongRemoteParam
`
	const defaultRemoteChild = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: shared-pkg
  version: 1.0.0
spec:
  resolvers:
    expectedParam:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: expectedParam
`
	const xdgConfigRemoteChild = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: shared-pkg
  version: 1.0.0
spec:
  resolvers:
    xdgConfigParam:
      resolve:
        with:
          - provider: parameter
            inputs:
              key: xdgConfigParam
`

	// Cache an artifact from a non-default remote (Built: false).
	_, err = localCat.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "shared-pkg",
		Version: semver.MustParse("1.0.0"),
		Remote:  "other.example.com/solutions",
	}, []byte(otherRemoteChild), nil, originAnnotations("other.example.com/solutions"), true)
	require.NoError(t, err)

	parentDir := t.TempDir()
	parentPath := filepath.Join(parentDir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bare-catalog-parent
  version: 1.0.0
bundle:
  solutions:
    - name: shared-pkg
      version: 1.0.0
spec:
  resolvers:
    useShared:
      resolve:
        with:
          - provider: solution
            inputs:
              source: shared-pkg
`)

	sol := loadLenientLocalSolution(t, parentPath)
	reg := newSolutionLintRegistry(t)

	// Without a matching default catalog, bare-name lookup must not pick other.example.com.
	resNoDefault := Solution(sol, parentPath, reg)
	assert.Len(t, findingsByRule(resNoDefault, ruleSolutionSourceUnresolved), 1)
	assert.Empty(t, findingsByRule(resNoDefault, ruleSolutionInputMissing))

	// With default catalog pointing to default.example.com (still uncached), other.example.com is still ignored.
	cfg := &config.Config{
		Settings: config.Settings{DefaultCatalog: "official"},
		Catalogs: []config.CatalogConfig{
			{
				Name: "official",
				Type: config.CatalogTypeOCI,
				URL:  "oci://default.example.com/solutions",
			},
		},
	}
	ctxWithDefault := config.WithConfig(context.Background(), cfg)
	resUncachedDefault := SolutionWithContext(ctxWithDefault, sol, parentPath, reg)
	assert.Len(t, findingsByRule(resUncachedDefault, ruleSolutionSourceUnresolved), 1)
	assert.Empty(t, findingsByRule(resUncachedDefault, ruleSolutionInputMissing))

	// Once default.example.com's artifact is cached locally, bare-name lookup validates against it.
	_, err = localCat.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "shared-pkg",
		Version: semver.MustParse("1.0.0"),
		Remote:  "default.example.com/solutions",
	}, []byte(defaultRemoteChild), nil, originAnnotations("default.example.com/solutions"), true)
	require.NoError(t, err)

	resCachedDefault := SolutionWithContext(ctxWithDefault, sol, parentPath, reg)
	assert.Empty(t, findingsByRule(resCachedDefault, ruleSolutionSourceUnresolved))
	missing := findingsByRule(resCachedDefault, ruleSolutionInputMissing)
	require.Len(t, missing, 1)
	assert.Contains(t, missing[0].Message, "expectedParam")

	// Context-free Solution(...) also honors XDG config.yaml defaultCatalog for CLI/MCP callers.
	writeTestYAML(t, filepath.Join(xdgConfig, settings.CliBinaryName, "config.yaml"), `settings:
  defaultCatalog: custom
catalogs:
  - name: custom
    type: oci
    url: oci://xdg.example.com/solutions
`)
	_, err = localCat.Store(context.Background(), catalog.Reference{
		Kind:    catalog.ArtifactKindSolution,
		Name:    "shared-pkg",
		Version: semver.MustParse("1.0.0"),
		Remote:  "xdg.example.com/solutions",
	}, []byte(xdgConfigRemoteChild), nil, originAnnotations("xdg.example.com/solutions"), true)
	require.NoError(t, err)

	resXDGConfig := Solution(sol, parentPath, reg)
	assert.Empty(t, findingsByRule(resXDGConfig, ruleSolutionSourceUnresolved))
	xdgMissing := findingsByRule(resXDGConfig, ruleSolutionInputMissing)
	require.Len(t, xdgMissing, 1)
	assert.Contains(t, xdgMissing[0].Message, "xdgConfigParam")
}

func TestLintChildSolutions_DistinctSharedPrimaryAliasesAndDedupCatalogBounds(t *testing.T) {
	xdgData := t.TempDir()
	xdgConfig := t.TempDir()
	t.Setenv(paths.EnvDataHome, xdgData)
	t.Setenv(paths.EnvConfigHome, xdgConfig)

	catDir := filepath.Join(xdgData, settings.CliBinaryName, paths.CatalogDirName)
	require.NoError(t, os.MkdirAll(catDir, 0o700))
	localCat, err := catalog.NewLocalCatalogAt(catDir, logr.Discard())
	require.NoError(t, err)

	// Store a v2 deduplicated catalog solution with two distinct parameter resolvers
	// sharing primary key 'shared' ([shared, firstAlias] vs [shared, secondAlias]).
	const dedupChildYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dedup-child
  version: 1.0.0
compose:
  - parts/extra.yaml
spec:
  resolvers:
    firstShared:
      resolve:
        with:
          - provider: parameter
            inputs:
              keys: [shared, firstAlias]
`
	const composedExtraYAML = `spec:
  resolvers:
    secondShared:
      resolve:
        with:
          - provider: parameter
            inputs:
              keys: [shared, secondAlias]
`
	dedupManifest := `{"version":2,"root":".","files":[` +
		fmt.Sprintf(`{"path":"parts/extra.yaml","size":%d,"digest":"","layer":2},`, len(composedExtraYAML)) +
		fmt.Sprintf(`{"path":"assets/unreferenced-huge.bin","size":%d,"digest":"","layer":3}`, bundler.DefaultMaxBundleSize+1024) +
		`]}`

	_, err = localCat.StoreDedup(
		context.Background(),
		catalog.Reference{
			Kind:    catalog.ArtifactKindSolution,
			Name:    "dedup-child",
			Version: semver.MustParse("1.0.0"),
		},
		[]byte(dedupChildYAML),
		[]byte(dedupManifest),
		nil,
		[][]byte{[]byte(composedExtraYAML), []byte("small-placeholder")},
		nil,
		true,
	)
	require.NoError(t, err)

	// Store a second v2 dedup child whose composed file itself declares size > DefaultMaxBundleSize.
	oversizedManifest := fmt.Sprintf(
		`{"version":2,"root":".","files":[{"path":"parts/extra.yaml","size":%d,"digest":"","layer":2}]}`,
		bundler.DefaultMaxBundleSize+1024,
	)
	_, err = localCat.StoreDedup(
		context.Background(),
		catalog.Reference{
			Kind:    catalog.ArtifactKindSolution,
			Name:    "oversized-dedup-child",
			Version: semver.MustParse("1.0.0"),
		},
		[]byte(dedupChildYAML),
		[]byte(oversizedManifest),
		nil,
		[][]byte{[]byte(composedExtraYAML)},
		nil,
		true,
	)
	require.NoError(t, err)

	parentDir := t.TempDir()
	parentPath := filepath.Join(parentDir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: dedup-and-aliases-parent
  version: 1.0.0
bundle:
  solutions:
    - name: dedup-child
      version: 1.0.0
    - name: oversized-dedup-child
      version: 1.0.0
spec:
  resolvers:
    partialSatisfied:
      description: Supplying firstAlias satisfies firstShared but NOT secondShared ([shared, secondAlias])
      resolve:
        with:
          - provider: solution
            inputs:
              source: dedup-child
              inputs:
                firstAlias: only-first
    bothSatisfied:
      description: Supplying shared satisfies both resolvers
      resolve:
        with:
          - provider: solution
            inputs:
              source: dedup-child
              inputs:
                shared: covers-both
    oversizedComposed:
      description: Oversized composed file is rejected before allocation
      resolve:
        with:
          - provider: solution
            inputs:
              source: oversized-dedup-child
`)

	sol := loadLenientLocalSolution(t, parentPath)
	res := Solution(sol, parentPath, newSolutionLintRegistry(t))

	missing := findingsByRule(res, ruleSolutionInputMissing)
	require.Len(t, missing, 1)
	assert.Contains(t, missing[0].Location, "partialSatisfied")
	assert.Contains(t, missing[0].Suggestion, "secondAlias")

	unresolved := findingsByRule(res, ruleSolutionSourceUnresolved)
	require.Len(t, unresolved, 1)
	assert.Contains(t, unresolved[0].Location, "oversizedComposed")
}

func BenchmarkLintChildSolutions(b *testing.B) {
	dir := b.TempDir()
	writeTestYAML(b, filepath.Join(dir, "child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bench-child
  version: 1.0.0
spec:
  resolvers:
    cluster:
      description: Cluster name
      resolve:
        with:
          - provider: parameter
            inputs:
              key: cluster
    region:
      description: Cloud region
      resolve:
        with:
          - provider: parameter
            inputs:
              key: region
              default: us-east-1
  workflow:
    actions:
      deploy:
        description: Deploy workload
        alias: d
        provider: exec
        inputs:
          command: echo
`)

	parentPath := filepath.Join(dir, "solution.yaml")
	writeTestYAML(b, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: bench-parent
  version: 1.0.0
spec:
  workflow:
    actions:
      stepOne:
        description: First child call
        provider: solution
        inputs:
          source: child
          actions: [d]
          inputs:
            cluster: c1
      stepTwo:
        description: Second child call hitting cache
        provider: solution
        inputs:
          source: child
          actions: [deploy]
          inputs:
            cluster: c2
            unknownKey: warn
`+childDependencyYAML)

	sol := loadLenientLocalSolution(b, parentPath)
	reg := newSolutionLintRegistry(b)

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		_ = Solution(sol, parentPath, reg)
	}
}

func TestLintChildSolutions_ForEachReachabilityAndMixedActionTargets(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	writeTestYAML(t, filepath.Join(dir, "child.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: foreach-child
  version: 1.0.0
spec:
  resolvers:
    seedItems:
      type: array
      resolve:
        with:
          - provider: static
            inputs:
              value: []
    emptyIterParam:
      type: array
      resolve:
        with:
          - provider: parameter
            forEach:
              in: []
            inputs:
              key: neverReadKey
    dynamicIterParam:
      type: array
      resolve:
        with:
          - provider: parameter
            forEach:
              in:
                rslvr: seedItems
            inputs:
              key: maybeReadKey
    nonEmptyIterParam:
      type: array
      resolve:
        with:
          - provider: parameter
            forEach:
              in:
                - one
            inputs:
              key: mustReadIterKey
    emptyFallbackChain:
      type: array
      resolve:
        with:
          - provider: parameter
            onError: continue
            inputs:
              key: primaryEmptyChain
          - provider: parameter
            forEach:
              in: []
            inputs:
              key: deadEmptyAlias
              default: unusedDefault
    stringEmptyFallbackChain:
      type: string
      resolve:
        with:
          - provider: parameter
            onError: continue
            inputs:
              key: primaryStringEmptyChain
          - provider: parameter
            forEach:
              in: []
            inputs:
              key: deadStringEmptyAlias
              default: unusedDefault
    dynamicFallbackChain:
      type: array
      resolve:
        with:
          - provider: parameter
            onError: continue
            inputs:
              key: primaryDynamicChain
          - provider: parameter
            forEach:
              in:
                expr: _.seedItems
            inputs:
              key: unverifiedDynamicAlias
              default: maybeUnusedDefault
  workflow:
    actions:
      deploy:
        description: Deploy action
        provider: exec
        inputs:
          command: echo
          args:
            - rslvr: nonEmptyIterParam
            - rslvr: emptyFallbackChain
            - rslvr: stringEmptyFallbackChain
            - rslvr: dynamicFallbackChain
`)

	parentPath := filepath.Join(dir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: foreach-parent
  version: 1.0.0
spec:
  workflow:
    actions:
      missingReads:
        description: Supplies only unreachable fallback aliases so primary and non-empty iteration keys remain missing
        provider: solution
        inputs:
          source: child
          actions:
            - deploy
          inputs:
            deadEmptyAlias: ignored
            deadStringEmptyAlias: ignored
            unverifiedDynamicAlias: ignored
      mixedTargetsWithAllowlist:
        description: Invalid action target aborts before child resolvers even when resolvers allowlist is set
        provider: solution
        inputs:
          source: child
          actions:
            - deploy
            - missingAction
          resolvers:
            - nonEmptyIterParam
`+childDependencyYAML)

	sol := loadLenientLocalSolution(t, parentPath)
	res := Solution(sol, parentPath, newSolutionLintRegistry(t))

	missing := findingsByRule(res, ruleSolutionInputMissing)
	require.Len(t, missing, 3)
	assert.Contains(t, missing[0].Message, "mustReadIterKey")
	assert.Contains(t, missing[1].Message, "primaryDynamicChain")
	assert.Contains(t, missing[2].Message, "primaryStringEmptyChain")
	for _, f := range missing {
		assert.NotContains(t, f.Message, "primaryEmptyChain")
		assert.Equal(t, "workflow.actions.missingReads.inputs.inputs", f.Location)
	}

	badTargets := findingsByRule(res, ruleSolutionTargetUnknown)
	require.Len(t, badTargets, 1)
	assert.Contains(t, badTargets[0].Message, "missingAction")
	assert.Equal(t, "workflow.actions.mixedTargetsWithAllowlist.inputs.actions[1]", badTargets[0].Location)
}

func TestLintChildSolutions_OversizedCatalogIndexRejected(t *testing.T) {
	xdgData := t.TempDir()
	t.Setenv("XDG_DATA_HOME", xdgData)

	catDir := filepath.Join(xdgData, settings.CliBinaryName, paths.CatalogDirName)
	require.NoError(t, os.MkdirAll(filepath.Join(catDir, "blobs", "sha256"), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(catDir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o600))

	indexPath := filepath.Join(catDir, "index.json")
	require.NoError(t, os.WriteFile(indexPath, []byte(`{}`), 0o600))
	require.NoError(t, os.Truncate(indexPath, maxCatalogMetadataBytes+1))

	dir := t.TempDir()
	parentPath := filepath.Join(dir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: oversized-index-parent
  version: 1.0.0
bundle:
  solutions:
    - name: demo-child
      version: 1.0.0
spec:
  workflow:
    actions:
      callCat:
        description: Attempts to resolve catalog child against oversized index
        provider: solution
        inputs:
          source: demo-child
`)

	sol := loadLenientLocalSolution(t, parentPath)
	res := Solution(sol, parentPath, newSolutionLintRegistry(t))

	unresolved := findingsByRule(res, ruleSolutionSourceUnresolved)
	require.Len(t, unresolved, 1)
	assert.Contains(t, unresolved[0].Message, "exceeds metadata size limit")
}

func TestHasBoundedOCILayout_RejectsOversizedManifestBlob(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`), 0o600))
	blobDir := filepath.Join(dir, "blobs", "sha256")
	require.NoError(t, os.MkdirAll(blobDir, 0o700))
	hexDigest := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	bigBlob := make([]byte, maxCatalogMetadataBytes+16)
	require.NoError(t, os.WriteFile(filepath.Join(blobDir, hexDigest), bigBlob, 0o600))
	idxJSON := fmt.Sprintf(`{"schemaVersion":2,"manifests":[{"mediaType":"application/vnd.oci.image.manifest.v1+json","digest":"sha256:%s","size":128}]}`, hexDigest)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.json"), []byte(idxJSON), 0o600))
	root, err := os.OpenRoot(dir)
	require.NoError(t, err)
	defer func() { _ = root.Close() }()
	assert.False(t, hasBoundedOCILayout(root))
}

func TestSolutionProviderLint_ChildExplicitAndInternalParams(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	subDir := filepath.Join(dir, "child")
	require.NoError(t, os.MkdirAll(subDir, 0o750))

	writeTestYAML(t, filepath.Join(subDir, "solution.yaml"), `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: child-with-internal-params
  version: 1.0.0
  description: Child solution with explicit-only and internal parameters
spec:
  resolvers:
    defaultEnv:
      description: Default workflow parameter
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: defaultEnv
              default: dev
    bakeTag:
      description: Explicit action parameter
      type: string
      resolve:
        with:
          - provider: parameter
            inputs:
              key: bakeTag
    internalOverride:
      description: Internal override parameter
      type: string
      internal: true
      resolve:
        with:
          - provider: parameter
            inputs:
              key: internalOverride
              default: off
  workflow:
    actions:
      deploy:
        description: Default deploy action
        provider: message
        inputs:
          message:
            expr: "_.defaultEnv"
      bake:
        description: Explicit bake action
        explicit: true
        provider: message
        inputs:
          message:
            expr: "_.bakeTag + ':' + _.internalOverride"
`)

	parentPath := filepath.Join(dir, "solution.yaml")
	writeTestYAML(t, parentPath, `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: parent-caller
  version: 1.0.0
  description: Calls child solution passing explicit and internal params
bundle:
  solutions:
    - name: child
      source:
        path: ./child/solution.yaml
spec:
  workflow:
    actions:
      invokeBake:
        description: Run child bake action
        provider: solution
        inputs:
          source: child
          actions: [bake]
          inputs:
            bakeTag: v1.0.0
            internalOverride: debug
`)

	sol := loadLenientLocalSolution(t, parentPath)
	res := Solution(sol, parentPath, newSolutionLintRegistry(t))
	assert.Empty(t, findingsByRule(res, ruleSolutionInputUnknown))
	assert.Empty(t, findingsByRule(res, ruleSolutionInputMissing))
}
