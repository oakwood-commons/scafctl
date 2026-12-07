// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package detail

import (
	"testing"

	"github.com/Masterminds/semver/v3"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildProviderFormSchema(t *testing.T) {
	t.Parallel()

	t.Run("nil descriptor returns error", func(t *testing.T) {
		t.Parallel()
		_, _, err := BuildProviderFormSchema(nil, "mycli", "")
		require.Error(t, err)
	})

	t.Run("builds form schema with operation enum and embedder binary name", func(t *testing.T) {
		t.Parallel()
		desc := &provider.Descriptor{
			Name:        "github",
			DisplayName: "GitHub",
			Description: "Interact with GitHub APIs",
			Version:     semver.MustParse("1.0.0"),
			Schema: &jsonschema.Schema{
				Type:     "object",
				Required: []string{"repo"},
				Properties: map[string]*jsonschema.Schema{
					"operation": {Type: "string", Description: "Action to execute"},
					"repo":      {Type: "string", Description: "Repository slug"},
					"title":     {Type: "string", Description: "Issue title"},
				},
			},
			Operations: []provider.OperationDescriptor{
				{Name: "get_repo", Description: "Fetch repository metadata"},
				{Name: "create_issue", Description: "Open a new issue"},
			},
		}

		raw, initial, err := BuildProviderFormSchema(desc, "mycli", "create_issue")
		require.NoError(t, err)
		assert.Equal(t, "create_issue", initial["operation"])

		_, ds, err := tui.ParseSchemaWithDisplay(raw)
		require.NoError(t, err)
		require.NotNil(t, ds)
		require.NotNil(t, ds.Form)
		assert.Equal(t, "mycli run provider github", ds.Form.CommandPrefix)
		assert.Equal(t, "positional-kv", ds.Form.ArgStyle)
		assert.Equal(t, "GitHub: create_issue", ds.Form.Title)
		assert.Equal(t, "Open a new issue", ds.Form.Description)

		// Field order: operation first (locked to the scoped operation), then required (repo), then optional (title).
		require.Len(t, ds.Form.Fields, 3)
		assert.Equal(t, "operation", ds.Form.Fields[0].Name)
		assert.Equal(t, []string{"create_issue"}, ds.Form.Fields[0].Enum)
		assert.Equal(t, "repo", ds.Form.Fields[1].Name)
		assert.Equal(t, "title", ds.Form.Fields[2].Name)

		// Unscoped form offers every declared operation in the dropdown.
		unscopedRaw, unscopedInitial, err := BuildProviderFormSchema(desc, "mycli", "")
		require.NoError(t, err)
		assert.Empty(t, unscopedInitial)
		_, unscopedDS, err := tui.ParseSchemaWithDisplay(unscopedRaw)
		require.NoError(t, err)
		require.NotNil(t, unscopedDS.Form)
		assert.ElementsMatch(t, []string{"get_repo", "create_issue"}, unscopedDS.Form.Fields[0].Enum)
	})

	t.Run("defaults empty binary name to scafctl", func(t *testing.T) {
		t.Parallel()
		desc := &provider.Descriptor{
			Name:        "static",
			Description: "Returns static values",
			Version:     semver.MustParse("1.0.0"),
		}
		raw, initial, err := BuildProviderFormSchema(desc, "", "")
		require.NoError(t, err)
		assert.Empty(t, initial)

		_, ds, err := tui.ParseSchemaWithDisplay(raw)
		require.NoError(t, err)
		require.NotNil(t, ds.Form)
		assert.Equal(t, "scafctl run provider static", ds.Form.CommandPrefix)
	})

	t.Run("does not pin optional operation ahead of required fields when no Operations declared", func(t *testing.T) {
		t.Parallel()
		desc := &provider.Descriptor{
			Name:        "http",
			DisplayName: "HTTP",
			Description: "HTTP client",
			Version:     semver.MustParse("1.0.0"),
			Schema: &jsonschema.Schema{
				Type:     "object",
				Required: []string{"url"},
				Properties: map[string]*jsonschema.Schema{
					"operation": {Type: "string", Description: "Optional state operation"},
					"url":       {Type: "string", Description: "Target URL"},
					"method":    {Type: "string", Description: "HTTP method"},
					"timeout":   {Type: "integer", Description: "Request timeout"},
				},
			},
		}

		raw, _, err := BuildProviderFormSchema(desc, "mycli", "")
		require.NoError(t, err)

		_, ds, err := tui.ParseSchemaWithDisplay(raw)
		require.NoError(t, err)
		require.NotNil(t, ds.Form)
		require.Len(t, ds.Form.Fields, 4)
		// Required field 'url' must appear first; optional 'operation' stays sorted with other optional fields.
		assert.Equal(t, "url", ds.Form.Fields[0].Name)
		assert.Equal(t, "method", ds.Form.Fields[1].Name)
		assert.Equal(t, "operation", ds.Form.Fields[2].Name)
		assert.Equal(t, "timeout", ds.Form.Fields[3].Name)
	})

	t.Run("pins required operation first even when Operations slice is empty", func(t *testing.T) {
		t.Parallel()
		desc := &provider.Descriptor{
			Name:        "custom-op",
			Description: "Provider with required operation",
			Version:     semver.MustParse("1.0.0"),
			Schema: &jsonschema.Schema{
				Type:     "object",
				Required: []string{"operation", "target"},
				Properties: map[string]*jsonschema.Schema{
					"operation": {Type: "string"},
					"target":    {Type: "string"},
					"alpha":     {Type: "string"},
				},
			},
		}

		raw, _, err := BuildProviderFormSchema(desc, "mycli", "")
		require.NoError(t, err)

		_, ds, err := tui.ParseSchemaWithDisplay(raw)
		require.NoError(t, err)
		require.NotNil(t, ds.Form)
		require.Len(t, ds.Form.Fields, 3)
		assert.Equal(t, "operation", ds.Form.Fields[0].Name)
		assert.Equal(t, "target", ds.Form.Fields[1].Name)
		assert.Equal(t, "alpha", ds.Form.Fields[2].Name)
	})

	t.Run("marks SensitiveFields as writeOnly password and preserves 64-bit integer defaults", func(t *testing.T) {
		t.Parallel()
		desc := &provider.Descriptor{
			Name:            "vault",
			Description:     "Secret backend",
			Version:         semver.MustParse("1.0.0"),
			SensitiveFields: []string{"apiToken"},
			Schema: &jsonschema.Schema{
				Type: "object",
				Properties: map[string]*jsonschema.Schema{
					"apiToken": {
						Type:        "string",
						Description: "Bearer token",
						Default:     []byte(`"leaked-default"`),
						Enum:        []any{"secret-a", "secret-b"},
					},
					"shardId": {
						Type:    "integer",
						Default: []byte(`9007199254740993`),
					},
				},
			},
		}

		raw, _, err := BuildProviderFormSchema(desc, "mycli", "")
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "leaked-default")
		assert.NotContains(t, string(raw), "secret-a")
		assert.Contains(t, string(raw), "9007199254740993")

		_, ds, err := tui.ParseSchemaWithDisplay(raw)
		require.NoError(t, err)
		require.NotNil(t, ds.Form)
		var tokenField *tui.FormFieldSchema
		for i := range ds.Form.Fields {
			if ds.Form.Fields[i].Name == "apiToken" {
				tokenField = &ds.Form.Fields[i]
			}
		}
		require.NotNil(t, tokenField)
		assert.True(t, tokenField.IsSecret())
		assert.True(t, tokenField.WriteOnly)
		assert.Equal(t, "password", tokenField.Format)
		assert.Empty(t, tokenField.Enum)
	})
}

func TestDecodeStructuredFormInputs_AndSchemaHints(t *testing.T) {
	t.Parallel()

	desc := &provider.Descriptor{
		Name:        "http",
		Description: "HTTP client",
		Version:     semver.MustParse("1.0.0"),
		Schema: &jsonschema.Schema{
			Type: "object",
			Properties: map[string]*jsonschema.Schema{
				"url":     {Type: "string", Description: "Target URL"},
				"headers": {Type: "object", Description: "HTTP headers"},
				"poll":    {Type: "object", Description: "Polling configuration"},
				"items":   {Type: "array", Items: &jsonschema.Schema{Type: "object"}},
				"body":    {Description: "Arbitrary request body"},
			},
		},
	}

	raw, _, err := BuildProviderFormSchema(desc, "mycli", "")
	require.NoError(t, err)
	assert.Contains(t, string(raw), "HTTP headers (JSON object)")
	assert.Contains(t, string(raw), "Arbitrary request body (JSON value)")

	decoded, err := DecodeStructuredFormInputs(desc, "", map[string]any{
		"url":     "https://example.com",
		"headers": `{"X-Test":"1"}`,
		"poll":    "   ",
		"items":   []string{`{"id":1}`, `{"id":2}`},
		"body":    `{"ok":true}`,
	})
	require.NoError(t, err)
	assert.Equal(t, "https://example.com", decoded["url"])
	assert.Equal(t, map[string]any{"X-Test": "1"}, decoded["headers"])
	_, hasPoll := decoded["poll"]
	assert.False(t, hasPoll, "empty optional object string should be omitted")
	assert.Equal(t, []any{map[string]any{"id": float64(1)}, map[string]any{"id": float64(2)}}, decoded["items"])
	assert.Equal(t, map[string]any{"ok": true}, decoded["body"])

	// Plain non-JSON strings remain strings on untyped fields.
	decodedPlain, err := DecodeStructuredFormInputs(desc, "", map[string]any{
		"body": "plain text payload",
	})
	require.NoError(t, err)
	assert.Equal(t, "plain text payload", decodedPlain["body"])

	// Invalid JSON on explicit object field returns a clear error.
	_, err = DecodeStructuredFormInputs(desc, "", map[string]any{
		"headers": "{bad json",
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `input "headers" must be a valid JSON object`)

	// Non-object JSON on explicit object field returns a clear error.
	_, err = DecodeStructuredFormInputs(desc, "", map[string]any{
		"headers": `["not", "an", "object"]`,
	})
	require.Error(t, err)
	assert.Contains(t, err.Error(), `input "headers" must be a JSON object`)
}
