// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package refs

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExtractResolverName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		path     string
		expected string
	}{
		{"._.config.host", "config"},
		{"._.port", "port"},
		{"_.config", "config"},
		{".config.host", "config"},
		{"config", "config"},
		{".__cwd", ""},
		{".__self.field", ""},
		{"._.__cwd", ""},
		{".__filePath", ""},
		{".__region", "__region"},
		{"._.__region.zone", "__region"},
		{"._internal", "_internal"},
		{"_", ""},
		{"", ""},
	}

	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			t.Parallel()
			result := ExtractResolverName(tt.path)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestExtractFromTemplate(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		template string
		expected []string
	}{
		{
			name:     "simple template",
			template: "{{ ._.config.host }}",
			expected: []string{"config"},
		},
		{
			name:     "multiple references",
			template: "{{ ._.config.host }}:{{ ._.port.number }}",
			expected: []string{"config", "port"},
		},
		{
			name:     "duplicate references",
			template: "{{ ._.config.host }} and {{ ._.config.port }}",
			expected: []string{"config"},
		},
		{
			name:     "skips __cwd and __self context variables while keeping non-reserved __region",
			template: "{{ .__cwd }}/out/{{ .__self }}:{{ .__region }}:{{ ._.config.host }}",
			expected: []string{"__region", "config"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			refs, err := ExtractFromTemplate(tt.template, "{{", "}}")
			require.NoError(t, err)
			assert.Equal(t, tt.expected, refs)
		})
	}
}

func TestExtractFromCEL(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		expr     string
		expected []string
	}{
		{
			name:     "simple expression",
			expr:     "_.config.host",
			expected: []string{"config"},
		},
		{
			name:     "multiple references",
			expr:     `_.config.host + ":" + string(_.port.value)`,
			expected: []string{"config", "port"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			refs, err := ExtractFromCEL(context.Background(), tt.expr)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, refs)
		})
	}
}

func TestExtractFromTemplateFile(t *testing.T) {
	t.Parallel()

	tempDir := t.TempDir()
	content := "Hello {{ ._.name.first }} {{ ._.config.value }}"
	templatePath := filepath.Join(tempDir, "test.tmpl")
	err := os.WriteFile(templatePath, []byte(content), 0o644)
	require.NoError(t, err)

	refs, err := ExtractFromTemplateFile(templatePath, "{{", "}}")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"name", "config"}, refs)
}

func TestExtractFromTemplateFile_NotFound(t *testing.T) {
	t.Parallel()

	_, err := ExtractFromTemplateFile("/nonexistent/file.tmpl", "{{", "}}")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "failed to read template file")
}

func TestReadStdin(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "simple content",
			input:    "hello world",
			expected: "hello world",
		},
		{
			name:     "content with trailing newline",
			input:    "hello world\n",
			expected: "hello world",
		},
		{
			name:     "multiline content",
			input:    "line1\nline2",
			expected: "line1\nline2",
		},
		{
			name:     "empty input",
			input:    "",
			expected: "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			reader := bytes.NewBufferString(tt.input)
			result, err := ReadStdin(reader)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, result)
		})
	}
}

func TestReadStdin_NilReader(t *testing.T) {
	t.Parallel()

	_, err := ReadStdin(nil)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "stdin is not available")
}

func TestExtractFromTemplate_ScopedReferences(t *testing.T) {
	t.Parallel()

	t.Run("with block excludes scoped refs", func(t *testing.T) {
		t.Parallel()
		refs, err := ExtractFromTemplate(`{{ with ._.config.data }}{{ .host }}{{ end }}`, "{{", "}}")
		require.NoError(t, err)
		assert.Contains(t, refs, "config")
		assert.NotContains(t, refs, "host")
	})

	t.Run("range block excludes scoped refs", func(t *testing.T) {
		t.Parallel()
		refs, err := ExtractFromTemplate(`{{ range ._.servers }}{{ .name }}{{ end }}`, "{{", "}}")
		require.NoError(t, err)
		assert.Contains(t, refs, "servers")
		assert.NotContains(t, refs, "name")
	})
}

// TestExtractFromTemplate_AuthorFunction is a regression test: extracting
// resolver references from a template on stdin/a file has no solution context
// and thus cannot know author-function names, but the extractor must still
// tolerate the unknown function and return the resolver references rather than
// failing to parse.
func TestExtractFromTemplate_AuthorFunction(t *testing.T) {
	t.Parallel()
	refs, err := ExtractFromTemplate(`{{ greet ._.env }} and {{ loud ._.appName }}`, "{{", "}}")
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{"env", "appName"}, refs)
}

func TestOutput_ToMap(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		output   Output
		expected map[string]any
	}{
		{
			name: "multiple references joined",
			output: Output{
				Source:     "{{ ._.config.host }}:{{ ._.port }}",
				SourceType: "template",
				References: []string{"config", "port"},
				Count:      2,
			},
			expected: map[string]any{
				"source":     "{{ ._.config.host }}:{{ ._.port }}",
				"sourceType": "template",
				"references": "config, port",
				"count":      2,
			},
		},
		{
			name: "single reference",
			output: Output{
				Source:     "_.config",
				SourceType: "cel-expression",
				References: []string{"config"},
				Count:      1,
			},
			expected: map[string]any{
				"source":     "_.config",
				"sourceType": "cel-expression",
				"references": "config",
				"count":      1,
			},
		},
		{
			name: "no references yields empty cell",
			output: Output{
				Source:     "static text",
				SourceType: "template",
				References: nil,
				Count:      0,
			},
			expected: map[string]any{
				"source":     "static text",
				"sourceType": "template",
				"references": "",
				"count":      0,
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.expected, tt.output.ToMap())
		})
	}
}

// TestRefsColumnOrder guards that the CSV column order stays aligned with the
// keys ToMap emits, so the header row and data cells never drift apart.
func TestRefsColumnOrder(t *testing.T) {
	t.Parallel()

	m := Output{}.ToMap()
	assert.Len(t, RefsColumnOrder, len(m), "column order must list every ToMap key")
	for _, col := range RefsColumnOrder {
		_, ok := m[col]
		assert.Truef(t, ok, "ToMap is missing column %q", col)
	}
}
