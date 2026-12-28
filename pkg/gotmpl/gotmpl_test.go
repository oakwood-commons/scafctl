// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package gotmpl

import (
	"context"
	"strings"
	"sync"
	"testing"
	"text/template"

	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewService(t *testing.T) {
	tests := []struct {
		name         string
		defaultFuncs template.FuncMap
		wantFuncs    bool
	}{
		{
			name:         "nil funcs creates empty map",
			defaultFuncs: nil,
			wantFuncs:    false,
		},
		{
			name: "with default funcs",
			defaultFuncs: template.FuncMap{
				"test": func() string { return "test" },
			},
			wantFuncs: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewService(tt.defaultFuncs)
			require.NotNil(t, svc)
			require.NotNil(t, svc.defaultFuncs)
			if tt.wantFuncs {
				assert.Len(t, svc.defaultFuncs, 1)
			}
		})
	}
}

func TestService_Execute_Basic(t *testing.T) {
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tests := []struct {
		name    string
		opts    TemplateOptions
		want    string
		wantErr bool
	}{
		{
			name: "simple template",
			opts: TemplateOptions{
				Name:    "test",
				Content: "Hello, {{.Name}}!",
				Data:    map[string]any{"Name": "World"},
			},
			want:    "Hello, World!",
			wantErr: false,
		},
		{
			name: "empty content",
			opts: TemplateOptions{
				Name:    "test",
				Content: "",
				Data:    nil,
			},
			wantErr: true,
		},
		{
			name: "no name provided",
			opts: TemplateOptions{
				Content: "Hello!",
				Data:    nil,
			},
			want:    "Hello!",
			wantErr: false,
		},
		{
			name: "template with loop",
			opts: TemplateOptions{
				Name:    "loop",
				Content: "{{range .Items}}{{.}},{{end}}",
				Data:    map[string]any{"Items": []string{"a", "b", "c"}},
			},
			want:    "a,b,c,",
			wantErr: false,
		},
		{
			name: "template with conditionals",
			opts: TemplateOptions{
				Name:    "conditional",
				Content: "{{if .Show}}visible{{else}}hidden{{end}}",
				Data:    map[string]any{"Show": true},
			},
			want:    "visible",
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewService(nil)
			result, err := svc.Execute(ctx, tt.opts)

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, result.Output)
		})
	}
}

func TestService_Execute_CustomDelimiters(t *testing.T) {
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tests := []struct {
		name       string
		leftDelim  string
		rightDelim string
		content    string
		data       any
		want       string
	}{
		{
			name:       "default delimiters",
			leftDelim:  "",
			rightDelim: "",
			content:    "{{.Name}}",
			data:       map[string]any{"Name": "Test"},
			want:       "Test",
		},
		{
			name:       "custom delimiters",
			leftDelim:  "[[",
			rightDelim: "]]",
			content:    "[[.Name]]",
			data:       map[string]any{"Name": "Custom"},
			want:       "Custom",
		},
		{
			name:       "curly brace delimiters",
			leftDelim:  "{%",
			rightDelim: "%}",
			content:    "{%.Name%}",
			data:       map[string]any{"Name": "Jinja"},
			want:       "Jinja",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewService(nil)
			result, err := svc.Execute(ctx, TemplateOptions{
				Name:       "delim-test",
				Content:    tt.content,
				Data:       tt.data,
				LeftDelim:  tt.leftDelim,
				RightDelim: tt.rightDelim,
			})

			require.NoError(t, err)
			assert.Equal(t, tt.want, result.Output)
		})
	}
}

func TestService_Execute_CustomFunctions(t *testing.T) {
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tests := []struct {
		name         string
		defaultFuncs template.FuncMap
		optsFuncs    template.FuncMap
		content      string
		want         string
	}{
		{
			name: "custom function",
			optsFuncs: template.FuncMap{
				"upper": strings.ToUpper,
			},
			content: "{{upper .Name}}",
			want:    "WORLD",
		},
		{
			name: "default function",
			defaultFuncs: template.FuncMap{
				"upper": strings.ToUpper,
			},
			content: "{{upper .Name}}",
			want:    "WORLD",
		},
		{
			name: "override default with custom",
			defaultFuncs: template.FuncMap{
				"transform": strings.ToUpper,
			},
			optsFuncs: template.FuncMap{
				"transform": strings.ToLower,
			},
			content: "{{transform .Name}}",
			want:    "world",
		},
		{
			name: "multiple functions",
			optsFuncs: template.FuncMap{
				"upper": strings.ToUpper,
				"lower": strings.ToLower,
			},
			content: "{{upper .First}} {{lower .Second}}",
			want:    "HELLO world",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewService(tt.defaultFuncs)
			result, err := svc.Execute(ctx, TemplateOptions{
				Name:    "func-test",
				Content: tt.content,
				Data: map[string]any{
					"Name":   "World",
					"First":  "hello",
					"Second": "WORLD",
				},
				Funcs: tt.optsFuncs,
			})

			require.NoError(t, err)
			assert.Equal(t, tt.want, result.Output)
		})
	}
}

func TestService_Execute_Replacements(t *testing.T) {
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tests := []struct {
		name         string
		content      string
		replacements []Replacement
		data         any
		want         string
		wantErr      bool
	}{
		{
			name:    "single replacement",
			content: "Hello {{.Name}}! Your age is {{AGE_PLACEHOLDER}}",
			replacements: []Replacement{
				{Find: "{{AGE_PLACEHOLDER}}", Replace: "TEMP_UUID"},
			},
			data: map[string]any{"Name": "John"},
			want: "Hello John! Your age is {{AGE_PLACEHOLDER}}",
		},
		{
			name:    "multiple replacements",
			content: "{{.Greeting}} LITERAL_1 and LITERAL_2",
			replacements: []Replacement{
				{Find: "LITERAL_1"},
				{Find: "LITERAL_2"},
			},
			data: map[string]any{"Greeting": "Hello"},
			want: "Hello LITERAL_1 and LITERAL_2",
		},
		{
			name:    "replacement not found",
			content: "{{.Name}}",
			replacements: []Replacement{
				{Find: "NOT_PRESENT"},
			},
			data: map[string]any{"Name": "Test"},
			want: "Test",
		},
		{
			name:    "empty find string",
			content: "{{.Name}}",
			replacements: []Replacement{
				{Find: ""},
			},
			data: map[string]any{"Name": "Test"},
			want: "Test",
		},
		{
			name:    "complex template with replacement",
			content: "{{range .Items}}{{.}} {{end}}KEEP_THIS",
			replacements: []Replacement{
				{Find: "KEEP_THIS", Replace: "SAFE_UUID"},
			},
			data: map[string]any{"Items": []string{"a", "b"}},
			want: "a b KEEP_THIS",
		},
		{
			name:    "restoreAs strips markers",
			content: "before <RAW>{{ .notParsed }}</RAW> after",
			replacements: []Replacement{
				{Find: "<RAW>{{ .notParsed }}</RAW>", RestoreAs: "{{ .notParsed }}"},
			},
			data: map[string]any{},
			want: "before {{ .notParsed }} after",
		},
		{
			name:    "restoreAs empty falls back to find",
			content: "keep VERBATIM here",
			replacements: []Replacement{
				{Find: "VERBATIM", RestoreAs: ""},
			},
			data: map[string]any{},
			want: "keep VERBATIM here",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewService(nil)
			result, err := svc.Execute(ctx, TemplateOptions{
				Name:         "replacement-test",
				Content:      tt.content,
				Data:         tt.data,
				Replacements: tt.replacements,
			})

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, result.Output)
		})
	}
}

func TestService_Execute_MissingKey(t *testing.T) {
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tests := []struct {
		name       string
		missingKey MissingKeyOption
		content    string
		data       any
		wantErr    bool
		want       string
	}{
		{
			name:       "default behavior - no error",
			missingKey: MissingKeyDefault,
			content:    "{{.Missing}}",
			data:       map[string]any{},
			wantErr:    false,
			want:       "<no value>",
		},
		{
			name:       "zero - returns zero value",
			missingKey: MissingKeyZero,
			content:    "{{.Missing}}",
			data:       map[string]any{},
			wantErr:    false,
			want:       "<no value>", // Still shows <no value> for non-existent keys
		},
		{
			name:       "error - stops execution",
			missingKey: MissingKeyError,
			content:    "{{.Missing}}",
			data:       map[string]any{},
			wantErr:    true,
		},
		{
			name:       "empty uses error default",
			missingKey: "",
			content:    "{{.Missing}}",
			data:       map[string]any{},
			wantErr:    true,
		},
		{
			name:       "invalid value is rejected",
			missingKey: "bogus",
			content:    "{{.Name}}",
			data:       map[string]any{"Name": "ok"},
			wantErr:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewService(nil)
			result, err := svc.Execute(ctx, TemplateOptions{
				Name:       "missing-key-test",
				Content:    tt.content,
				Data:       tt.data,
				MissingKey: tt.missingKey,
			})

			if tt.wantErr {
				assert.Error(t, err)
				return
			}

			require.NoError(t, err)
			assert.Equal(t, tt.want, result.Output)
		})
	}
}

func TestService_Execute_UnderscoreAlias(t *testing.T) {
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))
	svc := NewService(nil)

	t.Run("alias accesses map data", func(t *testing.T) {
		result, err := svc.Execute(ctx, TemplateOptions{
			Name:    "alias-test",
			Content: "{{._.name}}",
			Data:    map[string]any{"name": "world"},
		})
		require.NoError(t, err)
		assert.Equal(t, "world", result.Output)
	})

	t.Run("both direct and alias access work", func(t *testing.T) {
		result, err := svc.Execute(ctx, TemplateOptions{
			Name:    "alias-test",
			Content: "{{.name}} {{._.name}}",
			Data:    map[string]any{"name": "world"},
		})
		require.NoError(t, err)
		assert.Equal(t, "world world", result.Output)
	})

	t.Run("alias is shallow copy not self-reference", func(t *testing.T) {
		result, err := svc.Execute(ctx, TemplateOptions{
			Name:       "alias-test",
			Content:    "{{._._.name}}",
			Data:       map[string]any{"name": "world"},
			MissingKey: MissingKeyDefault,
		})
		require.NoError(t, err)
		assert.Equal(t, "<no value>", result.Output)
	})

	t.Run("not injected for non-map data", func(t *testing.T) {
		type custom struct{ Name string }
		result, err := svc.Execute(ctx, TemplateOptions{
			Name:    "alias-test",
			Content: "{{.Name}}",
			Data:    custom{Name: "world"},
		})
		require.NoError(t, err)
		assert.Equal(t, "world", result.Output)
	})

	t.Run("does not mutate caller map", func(t *testing.T) {
		data := map[string]any{"name": "world"}
		result, err := svc.Execute(ctx, TemplateOptions{
			Name:    "alias-test",
			Content: "{{._.name}}",
			Data:    data,
		})
		require.NoError(t, err)
		assert.Equal(t, "world", result.Output)
		assert.NotContains(t, data, "_", "Execute must not mutate the caller's data map")
	})

	t.Run("preserves existing underscore key", func(t *testing.T) {
		data := map[string]any{"_": []int{1, 2, 3}, "name": "world"}
		result, err := svc.Execute(ctx, TemplateOptions{
			Name:       "alias-test",
			Content:    "{{.name}}",
			Data:       data,
			MissingKey: MissingKeyDefault,
		})
		require.NoError(t, err)
		assert.Equal(t, "world", result.Output)
		// The original "_" value must not be replaced by the alias
		assert.Equal(t, []int{1, 2, 3}, data["_"], "existing _ key must be preserved")
	})
}

func TestService_Execute_DisableBuiltinFuncs(t *testing.T) {
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	defaultFuncs := template.FuncMap{
		"myFunc": func(s string) string { return "modified: " + s },
	}

	t.Run("with builtin funcs enabled", func(t *testing.T) {
		svc := NewService(defaultFuncs)
		result, err := svc.Execute(ctx, TemplateOptions{
			Name:                "test",
			Content:             "{{myFunc .Value}}",
			Data:                map[string]any{"Value": "test"},
			DisableBuiltinFuncs: false,
		})

		require.NoError(t, err)
		assert.Equal(t, "modified: test", result.Output)
	})

	t.Run("with builtin funcs disabled", func(t *testing.T) {
		svc := NewService(defaultFuncs)
		_, err := svc.Execute(ctx, TemplateOptions{
			Name:                "test",
			Content:             "{{myFunc .Value}}",
			Data:                map[string]any{"Value": "test"},
			DisableBuiltinFuncs: true,
		})

		// Should fail because myFunc is not available
		assert.Error(t, err)
	})
}

func TestService_Execute_ComplexScenario(t *testing.T) {
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	// Complex scenario combining multiple features
	svc := NewService(template.FuncMap{
		"default": func(s string) string {
			if s == "" {
				return "default-value"
			}
			return s
		},
	})

	result, err := svc.Execute(ctx, TemplateOptions{
		Name:       "complex.tmpl",
		Content:    "Name: [[.Name]], Age: [[.Age]], Literal: KEEP_ME, Default: [[default .Empty]]",
		LeftDelim:  "[[",
		RightDelim: "]]",
		Data: map[string]any{
			"Name":  "Alice",
			"Age":   30,
			"Empty": "",
		},
		Replacements: []Replacement{
			{Find: "KEEP_ME", Replace: "TEMP_LITERAL"},
		},
		Funcs: template.FuncMap{
			"custom": strings.ToUpper,
		},
	})

	require.NoError(t, err)
	assert.Equal(t, "Name: Alice, Age: 30, Literal: KEEP_ME, Default: default-value", result.Output)
	assert.Equal(t, "complex.tmpl", result.TemplateName)
}

func TestExecute_ConvenienceFunction(t *testing.T) {
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	result, err := Execute(ctx, TemplateOptions{
		Name:    "convenience-test",
		Content: "Hello, {{.Name}}!",
		Data:    map[string]any{"Name": "World"},
	})

	require.NoError(t, err)
	assert.Equal(t, "Hello, World!", result.Output)
	assert.Equal(t, "convenience-test", result.TemplateName)
}

func TestTruncateString(t *testing.T) {
	tests := []struct {
		name   string
		input  string
		maxLen int
		want   string
	}{
		{
			name:   "shorter than max",
			input:  "short",
			maxLen: 10,
			want:   "short",
		},
		{
			name:   "equal to max",
			input:  "exactly10c",
			maxLen: 10,
			want:   "exactly10c",
		},
		{
			name:   "longer than max",
			input:  "this is a very long string",
			maxLen: 10,
			want:   "this is a ...",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := truncateString(tt.input, tt.maxLen)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestService_Execute_ErrorCases(t *testing.T) {
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	tests := []struct {
		name    string
		opts    TemplateOptions
		wantErr string
	}{
		{
			name: "invalid template syntax",
			opts: TemplateOptions{
				Name:    "invalid",
				Content: "{{.Name",
				Data:    map[string]any{},
			},
			wantErr: "parse error",
		},
		{
			name: "undefined function",
			opts: TemplateOptions{
				Name:    "undefined-func",
				Content: "{{undefinedFunc .Name}}",
				Data:    map[string]any{"Name": "test"},
			},
			wantErr: "parse error",
		},
		{
			name: "execution error - wrong data type",
			opts: TemplateOptions{
				Name:    "type-error",
				Content: "{{range .Items}}{{.}}{{end}}",
				Data:    map[string]any{"Items": "not-a-slice"},
			},
			wantErr: "execution error",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := NewService(nil)
			_, err := svc.Execute(ctx, tt.opts)

			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
		})
	}
}

func TestService_Execute_ReplacementEdgeCases(t *testing.T) {
	ctx := logger.WithLogger(context.Background(), logger.Get(-1))

	t.Run("replacement removed by template logic", func(t *testing.T) {
		svc := NewService(nil)
		result, err := svc.Execute(ctx, TemplateOptions{
			Name:    "removed-replacement",
			Content: "{{if .Show}}LITERAL{{end}}",
			Data:    map[string]any{"Show": false},
			Replacements: []Replacement{
				{Find: "LITERAL", Replace: "UUID_TEST"},
			},
		})

		require.NoError(t, err)
		assert.Equal(t, "", result.Output)
		// Replacement was made but placeholder was removed by template logic
		assert.Equal(t, 1, result.ReplacementsMade)
	})

	t.Run("multiple occurrences of same replacement", func(t *testing.T) {
		svc := NewService(nil)
		result, err := svc.Execute(ctx, TemplateOptions{
			Name:    "multi-occurrence",
			Content: "LITERAL and LITERAL again",
			Data:    nil,
			Replacements: []Replacement{
				{Find: "LITERAL", Replace: "TEMP"},
			},
		})

		require.NoError(t, err)
		assert.Equal(t, "LITERAL and LITERAL again", result.Output)
	})
}

func TestValidateSyntax(t *testing.T) {
	tests := []struct {
		name       string
		content    string
		leftDelim  string
		rightDelim string
		wantErr    bool
	}{
		{name: "valid_simple", content: "Hello {{ .Name }}", wantErr: false},
		{name: "valid_range", content: "{{ range .Items }}{{ . }}{{ end }}", wantErr: false},
		{name: "valid_if_else", content: "{{ if .Active }}yes{{ else }}no{{ end }}", wantErr: false},
		{name: "valid_plain_text", content: "no template syntax here", wantErr: false},
		{name: "invalid_unclosed_action", content: "Hello {{ .Name", wantErr: true},
		{name: "invalid_unclosed_range", content: "{{ range .Items }}{{ . }}", wantErr: true},
		{name: "custom_delimiters_valid", content: "Hello <% .Name %>", leftDelim: "<%", rightDelim: "%>", wantErr: false},
		{name: "custom_left_delim_only", content: "Hello <% .Name }}", leftDelim: "<%", wantErr: false},
		{name: "custom_right_delim_only", content: "Hello {{ .Name %>", rightDelim: "%>", wantErr: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateSyntax(tt.content, tt.leftDelim, tt.rightDelim)
			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestValidateSyntax_SprigFunctions(t *testing.T) {
	// Sprig functions must be recognized during validation so that templates
	// using them are not rejected as invalid.
	//
	// In production, SetExtensionFuncMapFactory is called during app init.
	// For this test we wire it manually.
	initExtensionFactory(t)

	templates := []string{
		`{{ "hello.tpl" | replace ".tpl" "" }}`,
		`{{ "hello" | upper }}`,
		`{{ "HELLO" | lower }}`,
		`{{ " hello " | trim }}`,
		`{{ .value | default "fallback" }}`,
		`{{ list "a" "b" "c" | join "," }}`,
		`{{ "hello" | repeat 3 }}`,
		`{{ "hello world" | title }}`,
	}
	for _, tmpl := range templates {
		t.Run(tmpl, func(t *testing.T) {
			err := ValidateSyntax(tmpl, "", "")
			assert.NoError(t, err, "sprig function should be recognized")
		})
	}
}

func BenchmarkValidateSyntax(b *testing.B) {
	for i := 0; i < b.N; i++ {
		ValidateSyntax("Hello {{ .Name }}, you have {{ len .Items }} items", "", "")
	}
}

// initExtensionFactory sets up a minimal extension func map factory with sprig
// functions for tests that need it, and resets the state after the test.
func initExtensionFactory(t *testing.T) {
	t.Helper()

	extensionFuncMapMu.Lock()
	oldFactory := extensionFuncMapFactory
	extensionFuncMapFactory = sprigFuncMap
	extensionFuncMapMu.Unlock()

	t.Cleanup(func() {
		extensionFuncMapMu.Lock()
		extensionFuncMapFactory = oldFactory
		extensionFuncMapMu.Unlock()
	})
}

// sprigFuncMap returns a func map with common sprig functions for testing.
func sprigFuncMap() template.FuncMap {
	return template.FuncMap{
		"replace": func(old, repl, src string) string { return src },
		"upper":   func(s string) string { return s },
		"lower":   func(s string) string { return s },
		"trim":    func(s string) string { return s },
		"default": func(def, val any) any { return val },
		"list":    func(args ...any) []any { return args },
		"join":    func(sep string, v any) string { return "" },
		"repeat":  func(n int, s string) string { return s },
		"title":   func(s string) string { return s },
	}
}

func TestSetExtensionFuncMapFactory(t *testing.T) {
	// Reset after test
	defer func() {
		extensionFuncMapMu.Lock()
		extensionFuncMapFactory = nil
		extensionFuncMapMu.Unlock()
		extensionFuncMapOnce = sync.Once{}
	}()

	called := false
	SetExtensionFuncMapFactory(func() template.FuncMap {
		called = true
		return template.FuncMap{"myFunc": func() string { return "hello" }}
	})

	// Calling again should be a no-op (once)
	SetExtensionFuncMapFactory(func() template.FuncMap {
		return template.FuncMap{}
	})

	fm := getExtensionFuncMap()
	assert.NotNil(t, fm)
	_ = called // factory is called lazily by getExtensionFuncMap
}

func TestSetContextFuncBinderFactory(t *testing.T) {
	// Save and restore
	contextFuncBinderMu.Lock()
	orig := contextFuncBinderFactory
	contextFuncBinderMu.Unlock()
	defer func() {
		contextFuncBinderMu.Lock()
		contextFuncBinderFactory = orig
		contextFuncBinderMu.Unlock()
	}()

	SetContextFuncBinderFactory(func(ctx context.Context) template.FuncMap {
		return template.FuncMap{"ctxFunc": func() string { return "ctx" }}
	})

	fm := getContextFuncBinder(context.Background())
	assert.NotNil(t, fm)
	assert.Contains(t, fm, "ctxFunc")
}

// TestContextFuncBinder_RebindsOnCacheHit guards against a regression where a
// context-aware function bound at first parse gets frozen into the shared
// template cache: a second render of the same template must use the CURRENT
// context's binding, not the one captured when the cache entry was created.
func TestContextFuncBinder_RebindsOnCacheHit(t *testing.T) {
	contextFuncBinderMu.Lock()
	orig := contextFuncBinderFactory
	contextFuncBinderMu.Unlock()
	defer func() {
		contextFuncBinderMu.Lock()
		contextFuncBinderFactory = orig
		contextFuncBinderMu.Unlock()
	}()

	type ctxKey struct{}
	// The factory reads a value from the current context so the bound function's
	// output depends on which context is active at execution time.
	SetContextFuncBinderFactory(func(ctx context.Context) template.FuncMap {
		val, _ := ctx.Value(ctxKey{}).(string)
		return template.FuncMap{"whoami": func() string { return val }}
	})

	svc := NewService(nil)
	content := "{{ whoami }}"

	// The name must be registered at parse time (Go validates function names
	// during Parse); the real ctx-bound closure is substituted at execution.
	parseFuncs := template.FuncMap{"whoami": func() string { return "" }}

	ctx1 := context.WithValue(context.Background(), ctxKey{}, "first")
	out1, err := svc.Execute(ctx1, TemplateOptions{Content: content, Name: "rebind", Funcs: parseFuncs})
	require.NoError(t, err)
	assert.Equal(t, "first", out1.Output)

	// Same content/name => cache hit. The output must reflect ctx2, not ctx1.
	ctx2 := context.WithValue(context.Background(), ctxKey{}, "second")
	out2, err := svc.Execute(ctx2, TemplateOptions{Content: content, Name: "rebind", Funcs: parseFuncs})
	require.NoError(t, err)
	assert.Equal(t, "second", out2.Output)
}

// TestContextFuncBinder_ParsesWithoutExplicitFuncs guards the fix for
// context-bound functions (e.g. author-defined spec.functions helpers) that are
// supplied ONLY by the binder factory: a template invoking one must parse and
// execute even when the caller does NOT pass it in opts.Funcs. Before the fix,
// such a template failed to parse ("function X not defined") because context
// funcs were bound only at execution, not registered at parse time.
func TestContextFuncBinder_ParsesWithoutExplicitFuncs(t *testing.T) {
	contextFuncBinderMu.Lock()
	orig := contextFuncBinderFactory
	contextFuncBinderMu.Unlock()
	defer func() {
		contextFuncBinderMu.Lock()
		contextFuncBinderFactory = orig
		contextFuncBinderMu.Unlock()
	}()

	SetContextFuncBinderFactory(func(ctx context.Context) template.FuncMap {
		return template.FuncMap{"greet": func(who string) string { return "hi " + who }}
	})

	svc := NewService(nil)
	// No opts.Funcs -- greet is available only via the context binder factory.
	out, err := svc.Execute(context.Background(), TemplateOptions{
		Content: `{{ greet "world" }}`,
		Name:    "ctx-only-func",
	})
	require.NoError(t, err)
	assert.Equal(t, "hi world", out.Output)
}

// TestContextFuncBinder_CacheKeyIncludesFuncNames ensures two renders of the
// same content under different context function name sets do not collide in the
// template cache: a name available for one render must not leak into another
// where it is undefined.
func TestContextFuncBinder_CacheKeyIncludesFuncNames(t *testing.T) {
	contextFuncBinderMu.Lock()
	orig := contextFuncBinderFactory
	contextFuncBinderMu.Unlock()
	defer func() {
		contextFuncBinderMu.Lock()
		contextFuncBinderFactory = orig
		contextFuncBinderMu.Unlock()
	}()

	type ctxKey struct{}
	// The available function set depends on the active context.
	SetContextFuncBinderFactory(func(ctx context.Context) template.FuncMap {
		if v, _ := ctx.Value(ctxKey{}).(bool); v {
			return template.FuncMap{"greet": func() string { return "hi" }}
		}
		return nil
	})

	svc := NewService(nil)
	content := `{{ greet }}`

	// First render: greet is defined -> parses and executes.
	ctxWith := context.WithValue(context.Background(), ctxKey{}, true)
	out, err := svc.Execute(ctxWith, TemplateOptions{Content: content, Name: "cachekey"})
	require.NoError(t, err)
	assert.Equal(t, "hi", out.Output)

	// Same content, but greet is NOT defined in this context. The cache key must
	// differ (it includes the context func names), so this does not reuse the
	// first parse and instead fails as an undefined function.
	ctxWithout := context.Background()
	_, err = svc.Execute(ctxWithout, TemplateOptions{Content: content, Name: "cachekey"})
	require.Error(t, err)
}

func TestNewServiceRaw(t *testing.T) {
	svc := NewServiceRaw(nil)
	assert.NotNil(t, svc)

	svc2 := NewServiceRaw(template.FuncMap{"hello": func() string { return "world" }})
	assert.NotNil(t, svc2)
}

func TestExtFunction_GetName(t *testing.T) {
	f := ExtFunction{Name: "myFunc", Description: "A test function"}
	assert.Equal(t, "myFunc", f.GetName())
}

func TestExtFunctionList_FuncMap(t *testing.T) {
	sayHello := func() string { return "hello" }
	sayBye := func() string { return "bye" }

	list := ExtFunctionList{
		{Name: "hello", Func: template.FuncMap{"hello": sayHello}},
		{Name: "bye", Func: template.FuncMap{"bye": sayBye}},
	}

	fm := list.FuncMap()
	assert.Contains(t, fm, "hello")
	assert.Contains(t, fm, "bye")
}

func TestExtFunctionList_FuncMap_Empty(t *testing.T) {
	list := ExtFunctionList{}
	fm := list.FuncMap()
	assert.Empty(t, fm)
}

func TestExecute_UnderscoreAliasExcludesRequestMetadata(t *testing.T) {
	input := map[string]any{
		"env":         "prod",
		"__outputDir": "/tmp/out-dir",
		"__request": map[string]any{
			"authenticated": true,
			"callerType":    "user",
			"headers":       map[string]string{"x-tenant": "acme"},
			"claims":        map[string]any{"sub": "u-1"},
		},
	}

	res, err := Execute(context.Background(), TemplateOptions{
		Content: `{{ .__request.callerType }}|{{ .__outputDir }}|{{ range $k, $v := ._ }}{{ $k }}={{ $v }};{{ end }}`,
		Data:    input,
	})
	require.NoError(t, err)
	assert.Equal(t, "user|/tmp/out-dir|env=prod;", res.Output)
	assert.Contains(t, input, "__request", "caller map must not be mutated")
	assert.Contains(t, input, "__outputDir", "caller map must not be mutated")

	// Pre-populated "_" map containing __outputDir must also be cleaned without mutating the caller map.
	preAlias := map[string]any{
		"env":         "prod",
		"__outputDir": "/tmp/out-dir",
		"_": map[string]any{
			"env":         "prod",
			"__outputDir": "/tmp/out-dir",
		},
	}
	resPre, errPre := Execute(context.Background(), TemplateOptions{
		Content: `{{ .__outputDir }}|{{ range $k, $v := ._ }}{{ $k }}={{ $v }};{{ end }}`,
		Data:    preAlias,
	})
	require.NoError(t, errPre)
	assert.Equal(t, "/tmp/out-dir|env=prod;", resPre.Output)
	assert.Contains(t, preAlias["_"].(map[string]any), "__outputDir", "pre-existing alias map must not be mutated")
}
