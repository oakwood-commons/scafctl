// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package bundler

import (
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/action"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/spec"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCompose_WorkflowOutputs(t *testing.T) {
	t.Parallel()

	t.Run("merges workflow.outputs across composed files", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		sol := &solution.Solution{
			Compose: []string{"outputs.yaml"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"build": {Provider: "exec"},
					},
					Outputs: map[string]*action.WorkflowOutput{
						"primary": {
							Description: "From primary",
							Value:       &spec.ValueRef{Literal: "root-val"},
						},
					},
				},
			},
		}

		partYAML := []byte(`spec:
  workflow:
    outputs:
      secondary:
        description: From composed part
        sensitive: true
        value:
          expr: "__actions.build.status"
`)

		merged, err := Compose(sol, root, WithReadFileFunc(func(p string) ([]byte, error) {
			if filepath.Base(p) == "outputs.yaml" {
				return partYAML, nil
			}
			return nil, assert.AnError
		}))
		require.NoError(t, err)
		require.NotNil(t, merged.Spec.Workflow)
		require.Len(t, merged.Spec.Workflow.Outputs, 2)
		assert.Equal(t, "root-val", merged.Spec.Workflow.Outputs["primary"].Value.Literal)
		require.NotNil(t, merged.Spec.Workflow.Outputs["secondary"])
		assert.Equal(t, "From composed part", merged.Spec.Workflow.Outputs["secondary"].Description)
		assert.True(t, merged.Spec.Workflow.Outputs["secondary"].Sensitive)
		require.NotNil(t, merged.Spec.Workflow.Outputs["secondary"].Value.Expr)
		assert.Equal(t, "__actions.build.status", string(*merged.Spec.Workflow.Outputs["secondary"].Value.Expr))
	})

	t.Run("rejects duplicate workflow output names", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		sol := &solution.Solution{
			Compose: []string{"dup.yaml"},
			Spec: solution.Spec{
				Workflow: &action.Workflow{
					Actions: map[string]*action.Action{
						"build": {Provider: "exec"},
					},
					Outputs: map[string]*action.WorkflowOutput{
						"appUrl": {Value: &spec.ValueRef{Literal: "https://one.example"}},
					},
				},
			},
		}

		dupYAML := []byte(`spec:
  workflow:
    outputs:
      appUrl:
        value: "https://two.example"
`)

		_, err := Compose(sol, root, WithReadFileFunc(func(_ string) ([]byte, error) {
			return dupYAML, nil
		}))
		require.Error(t, err)
		assert.Contains(t, err.Error(), `duplicate workflow output "appUrl"`)
	})
}
