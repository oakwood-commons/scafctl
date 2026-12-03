// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gotmplprovider

import (
	"encoding/json"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// When this provider runs out of process, its inputs cross the plugin wire as
// JSON, so the scan context injected under gotmpl.DepScanContextKey arrives as a
// generic object instead of a gotmpl.DepScanContext. Both forms must produce the
// same dependencies.
func TestExtractDependencies_DepScanContextWireForm(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		template string
		scan     gotmpl.DepScanContext
		want     []string
	}{
		{
			name:     "forEach alias is not a dependency",
			template: "{{ .item.name }} {{ .env }}",
			scan:     gotmpl.DepScanContext{Aliases: map[string]bool{"item": true}},
			want:     []string{"env"},
		},
		{
			name:     "known data key is not a dependency",
			template: "{{ .appName }} {{ .other }} {{ ._.token }}",
			scan: gotmpl.DepScanContext{
				HasDataInput:     true,
				DataKeys:         map[string]bool{"appName": true},
				DataKeysComplete: true,
			},
			want: []string{"token", "other"},
		},
		{
			name:     "dynamic data keys skip bare fields",
			template: "{{ .anything }} {{ ._.token }}",
			scan:     gotmpl.DepScanContext{HasDataInput: true},
			want:     []string{"token"},
		},
		{
			name:     "empty context keeps every bare field",
			template: "{{ .a }} {{ .b }}",
			scan:     gotmpl.DepScanContext{},
			want:     []string{"a", "b"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			raw, err := json.Marshal(tt.scan)
			require.NoError(t, err)
			var wire any
			require.NoError(t, json.Unmarshal(raw, &wire))

			inProcess := extractDependencies(map[string]any{
				"template":               tt.template,
				gotmpl.DepScanContextKey: tt.scan,
			})
			outOfProcess := extractDependencies(map[string]any{
				"template":               tt.template,
				gotmpl.DepScanContextKey: wire,
			})

			assert.ElementsMatch(t, tt.want, inProcess, "in-process form")
			assert.Equal(t, inProcess, outOfProcess, "JSON object form must match the in-process form")
		})
	}
}

func TestReferencesWholeNamespace_DepScanContextWireForm(t *testing.T) {
	t.Parallel()

	scan := gotmpl.DepScanContext{HasDataInput: true, DataKeys: map[string]bool{"a": true}, DataKeysComplete: true}
	raw, err := json.Marshal(scan)
	require.NoError(t, err)
	var wire any
	require.NoError(t, json.Unmarshal(raw, &wire))

	inputs := func(v any) map[string]any {
		return map[string]any{"template": "{{ ._ }}", gotmpl.DepScanContextKey: v}
	}
	assert.True(t, ReferencesWholeNamespace(inputs(scan)))
	assert.Equal(t, ReferencesWholeNamespace(inputs(scan)), ReferencesWholeNamespace(inputs(wire)))
}

// A value under the reserved key that is not a scan context never stands in for
// one: the provider derives its context from the literal data map, as it does
// when the key is absent.
func TestExtractDependencies_ValueThatIsNotADepScanContext(t *testing.T) {
	t.Parallel()

	withKey := func(v any) map[string]any {
		return map[string]any{
			"template":               "{{ .a }} {{ .b }}",
			"data":                   map[string]any{"a": 1},
			gotmpl.DepScanContextKey: v,
		}
	}
	absent := extractDependencies(map[string]any{
		"template": "{{ .a }} {{ .b }}",
		"data":     map[string]any{"a": 1},
	})
	require.Equal(t, []string{"b"}, absent, "the literal data key is excluded when no context is injected")

	for name, v := range map[string]any{
		"empty object":     map[string]any{},
		"unrelated object": map[string]any{"template": "x"},
		"string":           "not a context",
		"nil":              nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, absent, extractDependencies(withKey(v)))
		})
	}
}
