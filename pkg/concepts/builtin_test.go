// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package concepts

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"
)

func TestBuiltinConcepts_ParameterExamplesUseKeyAndDefaultIdioms(t *testing.T) {
	t.Parallel()

	resolverConcept, ok := Get("resolver")
	require.True(t, ok)
	require.NotEmpty(t, resolverConcept.Examples)
	assert.Contains(t, resolverConcept.Examples[0], "key: region")
	assert.Contains(t, resolverConcept.Examples[0], "default: us-east-1")
	assert.NotContains(t, resolverConcept.Examples[0], "name: region")

	stateConcept, ok := Get("state")
	require.True(t, ok)
	require.NotEmpty(t, stateConcept.Examples)
	assert.Contains(t, stateConcept.Examples[0], "key: \"region\"")
	assert.Contains(t, stateConcept.Examples[0], "default: \"us-west-2\"")
	assert.NotContains(t, stateConcept.Examples[0], "provider: static")

	cvConcept, ok := Get("context-variables")
	require.True(t, ok)
	require.NotEmpty(t, cvConcept.Examples)
	assert.Contains(t, cvConcept.Examples[0], "key: name")
	assert.NotContains(t, cvConcept.Examples[0], "name: name")

	phaseConcept, ok := Get("phase-execution")
	require.True(t, ok)
	assert.Contains(t, phaseConcept.Explanation, "set 'default' directly on the parameter step")
	require.NotEmpty(t, phaseConcept.Examples)
	assert.Contains(t, phaseConcept.Examples[0], "key: region")
	assert.Contains(t, phaseConcept.Examples[0], "provider: env")
	assert.NotContains(t, phaseConcept.Examples[0], "name: region")

	// Guard every YAML snippet across all built-in concepts against invalid
	// parameter inputs.name or direct parameter -> literal static pairs.
	for _, c := range List() {
		for i, ex := range c.Examples {
			if !strings.Contains(ex, "provider: parameter") {
				continue
			}
			var doc map[string]any
			require.NoErrorf(t, yaml.Unmarshal([]byte(ex), &doc), "concept %q example[%d] must be valid YAML", c.Name, i)
			assertParameterStepsFollowIdioms(t, c.Name, doc)
		}
	}
}

func TestBuiltinConcepts_ProviderSelectionHierarchy(t *testing.T) {
	t.Parallel()

	for _, conceptName := range []string{"authoring-workflow", "provider"} {
		c, ok := Get(conceptName)
		require.Truef(t, ok, "concept %q must exist", conceptName)
		assert.Contains(t, c.Explanation, "Deterministic built-in and official providers first")
		assert.Contains(t, c.Explanation, "when, forEach, dependsOn")
		assert.Contains(t, c.Explanation, "exec strictly as the fallback relief valve")
		assert.Contains(t, c.Explanation, "disabled by default on the API server")
	}
}

func assertParameterStepsFollowIdioms(t *testing.T, conceptName string, node any) {
	t.Helper()
	switch v := node.(type) {
	case map[string]any:
		if withRaw, ok := v["with"].([]any); ok {
			for idx, item := range withRaw {
				step, isMap := item.(map[string]any)
				if !isMap || step["provider"] != "parameter" {
					continue
				}
				if inputs, hasInputs := step["inputs"].(map[string]any); hasInputs {
					_, hasInvalidName := inputs["name"]
					assert.Falsef(t, hasInvalidName, "concept %q parameter step[%d] must use 'key', not 'name'", conceptName, idx)
				}
				if idx+1 < len(withRaw) {
					nextStep, nextIsMap := withRaw[idx+1].(map[string]any)
					if nextIsMap && nextStep["provider"] == "static" {
						t.Fatalf("concept %q step[%d] models direct parameter -> static instead of default:", conceptName, idx)
					}
				}
			}
		}
		for _, child := range v {
			assertParameterStepsFollowIdioms(t, conceptName, child)
		}
	case []any:
		for _, child := range v {
			assertParameterStepsFollowIdioms(t, conceptName, child)
		}
	}
}
