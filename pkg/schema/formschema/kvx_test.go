// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package formschema

import (
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildKvxFormSchema(t *testing.T) {
	t.Parallel()

	t.Run("nil usage returns error", func(t *testing.T) {
		t.Parallel()
		_, err := BuildKvxFormSchema(nil, KvxFormConfig{})
		require.Error(t, err)
	})

	t.Run("builds positional-kv form schema with required-first ordering and secret masking", func(t *testing.T) {
		t.Parallel()
		omitDefaults := false
		usage := &inspect.UsageInfo{
			Name:        "deploy-app",
			DisplayName: "Deploy\x1b[31m App\nNext",
			Synopsis:    "Deploys a service\tcleanly",
			Run:         "mycli run solution -f solution.yaml",
			Params: []inspect.ParamUsage{
				{Name: "zebra", Type: "string", Description: "Optional last"},
				{Name: "env", Type: "string", Required: true, Description: "Target env", Default: "dev"},
				{Name: "apiKey", Type: "string", Required: true, Sensitive: true, Description: "Secret key"},
			},
			Actions: []inspect.ActionUsage{
				{Name: "deploy", Description: "Deploy service"},
			},
		}

		raw, err := BuildKvxFormSchemaJSON(usage, KvxFormConfig{
			OmitDefaults: &omitDefaults,
		})
		require.NoError(t, err)

		_, ds, err := tui.ParseSchemaWithDisplay(raw)
		require.NoError(t, err)
		require.NotNil(t, ds)
		require.NotNil(t, ds.Form)
		assert.Equal(t, "positional-kv", ds.Form.ArgStyle)
		assert.Equal(t, "deploy", ds.Form.Target)
		assert.Equal(t, "mycli run solution -f solution.yaml", ds.Form.CommandPrefix)
		assert.Equal(t, "run", ds.Form.ActionLabel)
		assert.False(t, ds.Form.EffectiveOmitDefaults())
		assert.Equal(t, "Deploy App Next", ds.Form.Title)
		assert.NotContains(t, ds.Form.Title, "\x1b")
		assert.NotContains(t, ds.Form.Title, "[31m")
		assert.NotContains(t, ds.Form.Title, "\n")

		// Required fields (apiKey, env) appear before optional field (zebra).
		require.Len(t, ds.Form.Fields, 3)
		assert.Equal(t, "apiKey", ds.Form.Fields[0].Name)
		assert.True(t, ds.Form.Fields[0].IsSecret())
		assert.Equal(t, "env", ds.Form.Fields[1].Name)
		assert.True(t, ds.Form.Fields[1].Required)
		assert.Equal(t, "zebra", ds.Form.Fields[2].Name)
		assert.False(t, ds.Form.Fields[2].Required)
	})

	t.Run("structured array default is converted to JSON string field", func(t *testing.T) {
		t.Parallel()
		usage := &inspect.UsageInfo{
			Name: "array-form",
			Params: []inspect.ParamUsage{
				{
					Name:    "endpoints",
					Type:    "array",
					Default: []any{map[string]any{"name": "primary", "weight": 100}},
				},
			},
		}

		raw, err := BuildKvxFormSchemaJSON(usage, KvxFormConfig{})
		require.NoError(t, err)

		_, ds, err := tui.ParseSchemaWithDisplay(raw)
		require.NoError(t, err)
		require.NotNil(t, ds)
		require.NotNil(t, ds.Form)
		require.Len(t, ds.Form.Fields, 1)
		assert.Equal(t, TypeString, ds.Form.Fields[0].Type)
		defStr, ok := ds.Form.Fields[0].Default.(string)
		require.True(t, ok, "structured array default should serialize as JSON string")
		assert.JSONEq(t, `[{"name":"primary","weight":100}]`, defStr)
	})
}
