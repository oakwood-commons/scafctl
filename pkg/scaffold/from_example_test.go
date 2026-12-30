// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scaffold

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/examples"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestFromExample_DefaultsAndMetadata(t *testing.T) {
	t.Parallel()

	res, err := FromExample(FromExampleOptions{
		Example: "render-config",
	})
	require.NoError(t, err)
	require.NotNil(t, res)

	assert.Equal(t, "render-config", res.Name)
	assert.Equal(t, "./render-config.yaml", res.Filename)
	assert.Contains(t, res.YAML, "name: render-config")
	assert.Contains(t, res.YAML, "# Starter Recipe: Render Typed Config")
	assert.Contains(t, res.Features, "parameters")
	assert.Contains(t, res.Features, "resolvers")
	assert.Contains(t, res.Features, "actions")
	assert.Contains(t, res.Features, "validation")
	assert.Contains(t, res.Features, "tests")
	assert.Contains(t, res.NextSteps[1], "scafctl validate -f ./render-config.yaml")
}

func TestFromExample_OverridesPreserveCommentsAndEmbedderBinary(t *testing.T) {
	t.Parallel()

	res, err := FromExample(FromExampleOptions{
		Example:     "render-config",
		Name:        "billing-config",
		Description: "Billing service config generator",
		Version:     "2.1.0",
		BinaryName:  "mycli",
	})
	require.NoError(t, err)
	require.NotNil(t, res)

	assert.Equal(t, "billing-config", res.Name)
	assert.Equal(t, "./billing-config.yaml", res.Filename)
	assert.Contains(t, res.YAML, "# Starter Recipe: Render Typed Config")
	assert.Contains(t, res.YAML, "name: billing-config")
	assert.Contains(t, res.YAML, "description: Billing service config generator")
	assert.Contains(t, res.YAML, `version: "2.1.0"`)
	assert.Contains(t, res.NextSteps[1], "mycli validate -f ./billing-config.yaml")
	assert.Contains(t, res.NextSteps[2], "mycli run solution -f ./billing-config.yaml")
	for _, step := range res.NextSteps {
		assert.NotContains(t, step, "scafctl")
	}
}

func TestFromExample_ActionsRecipeDefaultFilename(t *testing.T) {
	t.Parallel()

	res, err := FromExample(FromExampleOptions{
		Example:    "parallel-repo-checks",
		BinaryName: "mycli",
	})
	require.NoError(t, err)
	assert.Equal(t, "parallel-repo-checks", res.Name)
	assert.Equal(t, "./actions.yaml", res.Filename)
	assert.Contains(t, res.NextSteps[2], "mycli run action")

	renamed, err := FromExample(FromExampleOptions{
		Example: "parallel-repo-checks",
		Name:    "ci-checks",
	})
	require.NoError(t, err)
	assert.Equal(t, "./ci-checks.yaml", renamed.Filename)
	assert.Equal(t, "Validate the actions file: scafctl validate -f ./ci-checks.yaml", renamed.NextSteps[1])
	assert.Equal(t, "Run actions locally: scafctl run action -f ./ci-checks.yaml", renamed.NextSteps[2])

	customPath, err := FromExample(FromExampleOptions{
		Example:    "parallel-repo-checks",
		OutputFile: "tasks.yaml",
		BinaryName: "mycli",
	})
	require.NoError(t, err)
	assert.Equal(t, "Customize resolvers and actions in tasks.yaml", customPath.NextSteps[0])
	assert.Equal(t, "Validate the actions file: mycli validate -f tasks.yaml", customPath.NextSteps[1])
	assert.Equal(t, "Run actions locally: mycli run action -f tasks.yaml", customPath.NextSteps[2])

	nestedActions, err := FromExample(FromExampleOptions{
		Example:    "parallel-repo-checks",
		OutputFile: "sub/actions.yaml",
	})
	require.NoError(t, err)
	assert.Equal(t, "Run actions locally: scafctl run action -f sub/actions.yaml", nestedActions.NextSteps[2])

	discoverableSubdir, err := FromExample(FromExampleOptions{
		Example:    "parallel-repo-checks",
		OutputFile: "scafctl/actions.yaml",
	})
	require.NoError(t, err)
	assert.Equal(t, "Run actions locally: scafctl run action", discoverableSubdir.NextSteps[2])

	// Self-contained example sharing a directory with an independent sibling solution succeeds.
	stateRes, err := FromExample(FromExampleOptions{
		Example: "state-example",
	})
	require.NoError(t, err)
	assert.Equal(t, "state-example", stateRes.Name)
	assert.Contains(t, stateRes.YAML, "name: state-example")
}

func TestFromExample_StandaloneTopAndCategoryExamples(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name     string
		example  string
		wantName string
	}{
		{name: "root-level resolver-demo", example: "resolver-demo", wantName: "resolver-demo"},
		{name: "category-level cel-basics", example: "cel-basics", wantName: "cel-basics"},
		{name: "category-level hello-world-action", example: "hello-world-action", wantName: "hello-world-action"},
		{name: "category-level soldiff-demo-v1", example: "soldiff-demo-v1", wantName: "soldiff-demo-v1"},
		{name: "category-level auto-fetch-demo", example: "auto-fetch-demo", wantName: "auto-fetch-demo"},
		{name: "category-level taskfile-discovery", example: "taskfile-discovery", wantName: "taskfile-discovery"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			res, err := FromExample(FromExampleOptions{Example: tc.example})
			require.NoError(t, err)
			require.NotNil(t, res)
			assert.Equal(t, tc.wantName, res.Name)
			assert.NotEmpty(t, res.YAML)
		})
	}
}

func TestFromExample_Errors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		example     string
		wantErr     error
		wantContain string
	}{
		{name: "empty query", example: "   ", wantErr: examples.ErrExampleNotFound},
		{name: "not found", example: "nonexistent-recipe-xyz", wantErr: examples.ErrExampleNotFound},
		{name: "ambiguous", example: "hello-world", wantErr: examples.ErrAmbiguousExample},
		{name: "path traversal", example: "../../etc/passwd", wantErr: examples.ErrPathTraversal},
		{name: "non-solution config", example: "catalog/native-auth.yaml", wantErr: ErrNotSolutionExample},
		{name: "multi-file compose example", example: "compose-demo", wantErr: ErrMultiFileExample},
		{name: "multi-file template example", example: "template-mixed-tree", wantErr: ErrMultiFileExample},
		{
			name:        "multi-file category-level template-render example",
			example:     "template-render",
			wantErr:     ErrMultiFileExample,
			wantContain: "template-render/",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := FromExample(FromExampleOptions{Example: tc.example})
			require.Error(t, err)
			assert.ErrorIs(t, err, tc.wantErr)
			if tc.wantContain != "" {
				assert.Contains(t, err.Error(), tc.wantContain)
			}
		})
	}
}

func TestFromExampleFromContent_MetadataFallbacksAndFeatures(t *testing.T) {
	t.Parallel()

	t.Run("handles null metadata without duplicate keys and detects transforms and composition", func(t *testing.T) {
		t.Parallel()
		raw := `apiVersion: scafctl.io/v1
kind: Solution
metadata: null
compose:
  - ./partials.yaml
spec:
  resolvers:
    greeting:
      resolve:
        with:
          - provider: static
            inputs:
              value: hi
      transform:
        with:
          - provider: cel
            inputs:
              expression: __self.upperAscii()
`
		res, err := fromExampleFromContent("solutions/demo/solution.yaml", raw, FromExampleOptions{
			Name:        "overridden-app",
			Description: "Updated description",
			Version:     "1.2.3",
		})
		require.NoError(t, err)
		assert.Equal(t, "overridden-app", res.Name)
		assert.Equal(t, "./overridden-app.yaml", res.Filename)
		assert.Contains(t, res.Features, "composition")
		assert.Contains(t, res.Features, "resolvers")
		assert.Contains(t, res.Features, "transforms")

		var parsed map[string]any
		require.NoError(t, yaml.Unmarshal([]byte(res.YAML), &parsed))
		meta, ok := parsed["metadata"].(map[string]any)
		require.True(t, ok, "metadata must unmarshal as a single valid mapping")
		assert.Equal(t, "overridden-app", meta["name"])
		assert.Equal(t, "Updated description", meta["description"])
		assert.Equal(t, "1.2.3", meta["version"])
	})

	t.Run("handles missing metadata cleanly", func(t *testing.T) {
		t.Parallel()
		raw := `apiVersion: scafctl.io/v1
kind: Solution
spec: {}
`
		res, err := fromExampleFromContent("solutions/minimal-demo.yaml", raw, FromExampleOptions{
			Name: "fresh-app",
		})
		require.NoError(t, err)
		assert.Equal(t, "fresh-app", res.Name)
		var parsed map[string]any
		require.NoError(t, yaml.Unmarshal([]byte(res.YAML), &parsed))
		meta := parsed["metadata"].(map[string]any)
		assert.Equal(t, "fresh-app", meta["name"])
	})
}
