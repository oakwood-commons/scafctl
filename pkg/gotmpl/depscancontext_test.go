// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gotmpl

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDepScanContextFromValue(t *testing.T) {
	t.Parallel()

	full := DepScanContext{
		HasDataInput:     true,
		DataKeys:         map[string]bool{"appName": true, "env": true},
		DataKeysComplete: true,
		Aliases:          map[string]bool{"item": true},
	}

	// wire is what an out-of-process provider receives: the struct marshaled to
	// JSON and decoded into a generic value.
	var wire any
	raw, err := json.Marshal(full)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(raw, &wire))

	tests := []struct {
		name   string
		in     any
		want   DepScanContext
		wantOK bool
	}{
		{name: "struct", in: full, want: full, wantOK: true},
		{name: "zero struct", in: DepScanContext{}, wantOK: true},
		{name: "JSON object from the struct", in: wire, want: full, wantOK: true},
		{
			name: "JSON object from the zero struct",
			in: map[string]any{
				"HasDataInput": false, "DataKeys": nil, "DataKeysComplete": false, "Aliases": nil,
			},
			wantOK: true,
		},
		{
			name: "JSON object with lower camel case names",
			in: map[string]any{
				"hasDataInput":     true,
				"dataKeys":         map[string]any{"appName": true, "env": true},
				"dataKeysComplete": true,
				"aliases":          map[string]any{"item": true},
			},
			want:   full,
			wantOK: true,
		},
		{
			name:   "JSON object with one field in another case",
			in:     map[string]any{"HASDATAINPUT": true},
			want:   DepScanContext{HasDataInput: true},
			wantOK: true,
		},
		{name: "JSON object with some of the fields", in: map[string]any{"Aliases": map[string]any{"x": true}}, want: DepScanContext{Aliases: map[string]bool{"x": true}}, wantOK: true},
		{name: "empty JSON object is not a context", in: map[string]any{}},
		{name: "JSON object with only unrelated keys is not a context", in: map[string]any{"template": "x", "data": map[string]any{}}},
		{name: "JSON object of the wrong shape", in: map[string]any{"HasDataInput": "yes"}},
		{name: "JSON object that cannot be marshaled", in: map[string]any{"DataKeys": func() {}}},
		{name: "pointer to struct", in: &DepScanContext{HasDataInput: true}, want: DepScanContext{HasDataInput: true}, wantOK: true},
		{name: "pointer to full struct", in: &full, want: full, wantOK: true},
		{name: "pointer to zero struct", in: &DepScanContext{}, wantOK: true},
		{name: "nil pointer to struct", in: (*DepScanContext)(nil)},
		{name: "nil", in: nil},
		{name: "string", in: "not a context"},
		{name: "map of another type", in: map[string]bool{"item": true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := DepScanContextFromValue(tt.in)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}
