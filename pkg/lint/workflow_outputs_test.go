// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package lint

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLintWorkflowOutputs(t *testing.T) {
	t.Parallel()

	reg, err := builtin.DefaultRegistry(t.Context())
	require.NoError(t, err)

	t.Run("valid workflow.outputs passes schema lint and marks referenced resolver used", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		raw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: wf-outputs-valid
  version: 1.0.0
  description: Test valid workflow.outputs
spec:
  resolvers:
    host:
      description: Target host
      resolve:
        with:
          - provider: static
            inputs:
              value: app.example.test
  workflow:
    actions:
      announce:
        description: Emit message
        provider: message
        inputs:
          message: hello
    outputs:
      url:
        description: Public URL
        value:
          tmpl: "https://{{ .host }}/status"
      status:
        value:
          expr: "__actions.announce.status"
`)
		require.NoError(t, os.WriteFile(solFile, raw, 0o600))
		var sol solution.Solution
		require.NoError(t, sol.LoadFromBytes(raw))
		sol.SetPath(solFile)

		res := Solution(&sol, solFile, reg)
		for _, f := range res.Findings {
			assert.NotEqual(t, SeverityError, f.Severity, "unexpected error finding: %+v", f)
			assert.NotEqual(t, "unused-resolver", f.RuleName, "resolver referenced only by workflow.outputs must not be reported unused")
		}
	})

	t.Run("flags invalid CEL, invalid template, unknown resolver, and unknown action references", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		raw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: wf-outputs-invalid
  version: 1.0.0
  description: Test invalid workflow.outputs
spec:
  resolvers:
    host:
      description: Host
      resolve:
        with:
          - provider: static
            inputs:
              value: example.test
  workflow:
    actions:
      announce:
        description: Emit message
        provider: message
        inputs:
          message:
            rslvr: host
    outputs:
      badExpr:
        value:
          expr: "1 + ("
      badTmpl:
        value:
          tmpl: "{{ .host"
      badResolver:
        value:
          expr: "_.doesNotExist"
      badAction:
        value:
          expr: "__actions.noSuchAction.status"
`)
		require.NoError(t, os.WriteFile(solFile, raw, 0o600))
		var sol solution.Solution
		require.NoError(t, sol.LoadFromBytes(raw))
		sol.SetPath(solFile)

		res := Solution(&sol, solFile, reg)
		rulesByLoc := make([]string, 0, len(res.Findings))
		for _, f := range res.Findings {
			rulesByLoc = append(rulesByLoc, f.RuleName+"@"+f.Location)
		}
		assert.Contains(t, rulesByLoc, "invalid-expression@workflow.outputs.badExpr.value")
		assert.Contains(t, rulesByLoc, "invalid-template@workflow.outputs.badTmpl.value")
		assert.Contains(t, rulesByLoc, "unknown-resolver-reference@spec.workflow.outputs.badResolver.value")
		assert.Contains(t, rulesByLoc, "workflow-validation@workflow.outputs.badAction")
	})

	t.Run("composed partial contributing workflow.outputs passes compose-part schema lint", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		partFile := filepath.Join(dir, "outputs.yaml")
		partRaw := []byte(`spec:
  workflow:
    outputs:
      summary:
        description: Summary output
        value:
          expr: "__actions.announce.status"
`)
		require.NoError(t, os.WriteFile(partFile, partRaw, 0o600))

		solFile := filepath.Join(dir, "solution.yaml")
		rootRaw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: wf-outputs-composed
  version: 1.0.0
  description: Test composed workflow.outputs
compose:
  - outputs.yaml
spec:
  workflow:
    actions:
      announce:
        description: Emit message
        provider: message
        inputs:
          message: ok
`)
		require.NoError(t, os.WriteFile(solFile, rootRaw, 0o600))
		var sol solution.Solution
		require.NoError(t, sol.LoadFromBytes(rootRaw))
		sol.SetPath(solFile)

		composed, err := bundler.Compose(&sol, dir)
		require.NoError(t, err)

		res := Solution(composed, solFile, reg)
		for _, f := range res.Findings {
			assert.NotEqual(t, SeverityError, f.Severity, "unexpected error finding: %+v", f)
		}
	})

	t.Run("nested ValueRef maps inside literal outputs are linted and outputs-only workflow does not warn empty-workflow", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		raw := []byte(`apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: wf-outputs-nested-and-only
  version: 1.0.0
  description: Test nested ValueRef linting and outputs-only workflow
spec:
  workflow:
    outputs:
      structured:
        value:
          badExpr:
            expr: "1 + ("
          badTmpl:
            tmpl: "{{ .oops"
`)
		require.NoError(t, os.WriteFile(solFile, raw, 0o600))
		var sol solution.Solution
		require.NoError(t, sol.LoadFromBytes(raw))
		sol.SetPath(solFile)

		res := Solution(&sol, solFile, reg)
		rules := make([]string, 0, len(res.Findings))
		for _, f := range res.Findings {
			rules = append(rules, f.RuleName+"@"+f.Location)
			assert.NotEqual(t, "empty-workflow", f.RuleName, "workflow with outputs should not trigger empty-workflow")
		}
		assert.Contains(t, rules, "invalid-expression@workflow.outputs.structured.value.badExpr")
		assert.Contains(t, rules, "invalid-template@workflow.outputs.structured.value.badTmpl")
	})

	t.Run("mergeInMemoryComposePart merges workflow.outputs and rejects duplicates", func(t *testing.T) {
		t.Parallel()

		base := &solution.Solution{}
		part1 := &inMemoryComposePart{}
		part1.Spec.Workflow = &action.Workflow{
			Outputs: map[string]*action.WorkflowOutput{
				"url": {Value: &spec.ValueRef{Literal: "https://one.example.test"}},
			},
		}
		part2 := &inMemoryComposePart{}
		part2.Spec.Workflow = &action.Workflow{
			Outputs: map[string]*action.WorkflowOutput{
				"version": {Value: &spec.ValueRef{Literal: "1.0"}},
			},
		}
		dup := &inMemoryComposePart{}
		dup.Spec.Workflow = &action.Workflow{
			Outputs: map[string]*action.WorkflowOutput{
				"url": {Value: &spec.ValueRef{Literal: "https://dup.example.test"}},
			},
		}

		require.NoError(t, mergeInMemoryComposePart(base, part1, "part1.yaml"))
		require.NoError(t, mergeInMemoryComposePart(base, part2, "part2.yaml"))
		require.Contains(t, base.Spec.Workflow.Outputs, "url")
		require.Contains(t, base.Spec.Workflow.Outputs, "version")

		err := mergeInMemoryComposePart(base, dup, "dup.yaml")
		require.Error(t, err)
		assert.Contains(t, err.Error(), `duplicate workflow output "url"`)
	})

	t.Run("mergeInMemoryComposePart merges workflow.defaultOutputDir and rejects duplicates", func(t *testing.T) {
		t.Parallel()

		base := &solution.Solution{}
		part1 := &inMemoryComposePart{}
		part1.Spec.Workflow = &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "./out"},
		}
		part2 := &inMemoryComposePart{}
		part2.Spec.Workflow = &action.Workflow{
			DefaultOutputDir: &spec.ValueRef{Literal: "./other"},
		}

		require.NoError(t, mergeInMemoryComposePart(base, part1, "part1.yaml"))
		require.NotNil(t, base.Spec.Workflow.DefaultOutputDir)
		assert.Equal(t, "./out", base.Spec.Workflow.DefaultOutputDir.Literal)

		err := mergeInMemoryComposePart(base, part2, "part2.yaml")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "duplicate workflow.defaultOutputDir")
	})
}
