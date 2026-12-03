// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/gotmpl"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/celprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/gotmplprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/messageprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Each reference provider exists to exercise one seam of the plugin wire:
//
//   - static: every value type a provider can return or be given.
//   - go-template: dependency extraction, integer counts and string-slice paths
//     in outputs, and the injected scan context.
//   - file: errors from the operating system, string-slice and integer outputs,
//     dry-run, and side effects on disk.
//   - message: output written to the terminal while the call runs.
//   - cel: dry-run and dependency extraction.
//
// The tables below hold only behavior that is identical in both forms. A known
// difference is not a row here: it is pinned, with its classification, in
// TestParity_PinnedDifferences.

// parityCase is one input run against both forms of a provider.
type parityCase struct {
	name  string
	input map[string]any

	// files are written to the working directory before each form runs.
	files map[string]string

	// dryRun runs the call in dry-run mode.
	dryRun bool

	// wantErr, when set, makes both forms required to fail with an error
	// containing it. When empty, both forms are required to succeed.
	wantErr string
}

func okCase(name string, input map[string]any) parityCase {
	return parityCase{name: name, input: input}
}

func failCase(name string, input map[string]any, wantErr string) parityCase {
	return parityCase{name: name, input: input, wantErr: wantErr}
}

func (c parityCase) withFiles(files map[string]string) parityCase {
	c.files = files
	return c
}

func (c parityCase) dry() parityCase {
	c.dryRun = true
	return c
}

// runWireParityTable runs the cases against the provider served over the
// in-memory wire.
func runWireParityTable(t *testing.T, p provider.Provider, modes []parityHostMode, cases []parityCase) {
	t.Helper()
	runParityTable(t, p, newParityWrapper(t, p), modes, cases)
}

// runParityTable runs every case in every host mode against the built-in
// provider and its plugin form, wrapped. For each it requires the same canonical
// output, the same error text and exit-code class, the same terminal output, the
// same files left on disk, and the same WhatIf text.
func runParityTable(t *testing.T, p provider.Provider, wrapped *ProviderWrapper, modes []parityHostMode, cases []parityCase) {
	t.Helper()

	name := p.Descriptor().Name

	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			for _, tc := range cases {
				t.Run(tc.name, func(t *testing.T) {
					dir := t.TempDir()
					base := provider.WithDryRun(provider.WithWorkingDirectory(context.Background(), dir), tc.dryRun)

					// Each form starts from the same files and the same directory,
					// so absolute paths in its output are identical too.
					form := func(run func(ctx context.Context) (*provider.Output, error)) (parityResult, parityTerminal, map[string]string) {
						parityResetTree(t, dir, tc.files)
						ctx, written := mode.apply(base)
						out, err := run(ctx)
						return parityResult{out: out, err: err}, written(), paritySnapshotTree(t, dir)
					}
					want, wantTerm, wantTree := form(func(ctx context.Context) (*provider.Output, error) {
						return p.Execute(ctx, tc.input)
					})
					got, gotTerm, gotTree := form(func(ctx context.Context) (*provider.Output, error) {
						return wrapped.Execute(ctx, tc.input)
					})

					failed := requireParity(t, name, want, got)
					if tc.wantErr == "" {
						require.False(t, failed, "expected both forms to succeed, got %v", want.err)
					} else {
						require.True(t, failed, "expected both forms to fail with %q", tc.wantErr)
						assert.Contains(t, want.err.Error(), tc.wantErr)
					}
					assert.Equal(t, wantTerm, gotTerm, "terminal output")
					assert.Equal(t, wantTree, gotTree, "files left on disk")
					assert.Equal(t, parityWhatIf(base, p, tc.input), parityWhatIf(base, wrapped, tc.input), "WhatIf text")
				})
			}
		})
	}
}

func TestParity_Static(t *testing.T) {
	nested := map[string]any{
		"a": map[string]any{"b": []any{1, "x", true, nil, 2.5, map[string]any{"c": []any{}}}},
	}
	var deep any = "leaf"
	for range 20 {
		deep = map[string]any{"k": deep}
	}
	value := func(v any) map[string]any { return map[string]any{"value": v} }

	runWireParityTable(t, staticprovider.New(), parityHostModes, []parityCase{
		okCase("string", value("hello")),
		okCase("empty string", value("")),
		okCase("unicode and control characters", value("h\u00e9llo \U0001F600\nsecond line\ttab")),
		okCase("one mebibyte string", value(strings.Repeat("0123456789abcdef", 64*1024))),
		okCase("int", value(42)),
		okCase("negative int", value(-7)),
		okCase("zero", value(0)),
		okCase("float", value(1.5)),
		okCase("integral float", value(3.0)),
		okCase("float with rounding error", value(0.1+0.2)),
		okCase("large exponent float", value(1e21)),
		okCase("small exponent float", value(1e-7)),
		okCase("true", value(true)),
		okCase("false", value(false)),
		okCase("nil value", value(nil)),
		okCase("nested map and array", value(nested)),
		okCase("deeply nested map", value(deep)),
		okCase("string slice", value([]string{"a", "b"})),
		okCase("int slice", value([]int{1, 2})),
		okCase("slice with nil element", value([]any{nil, "x"})),
		okCase("map with string values", value(map[string]string{"k": "v"})),
		okCase("empty map", value(map[string]any{})),
		okCase("empty slice", value([]any{})),
		okCase("extra input is ignored", map[string]any{"value": 1, "other": "x"}),
		okCase("dry-run has no effect", value("x")).dry(),
		failCase("absent value", map[string]any{}, "missing required input: value"),
		failCase("nil inputs", nil, "missing required input: value"),
	})
}

func TestParity_CEL(t *testing.T) {
	expr := func(e string) map[string]any { return map[string]any{"expression": e} }
	withVars := func(e string, vars map[string]any) map[string]any {
		return map[string]any{"expression": e, "variables": vars}
	}

	runWireParityTable(t, celprovider.NewCelProvider(), parityHostModes, []parityCase{
		okCase("integer arithmetic", expr("1 + 2 * 3")),
		okCase("string concatenation", expr("'a' + 'b'")),
		okCase("boolean logic", expr("1 < 2 && 'a' == 'a'")),
		okCase("list macro", expr("[1, 2, 3].map(i, i * 2)")),
		okCase("map literal", expr("{'a': 1, 'b': [true, 'x']}")),
		okCase("null", expr("null")),
		okCase("timestamp", expr("timestamp('2024-01-02T03:04:05Z')")),
		okCase("duration", expr("duration('1h')")),
		okCase("empty resolver namespace", expr("size(_)")),
		okCase("string variable", withVars("greeting + ' world'", map[string]any{"greeting": "hello"})),
		okCase("float variable", withVars("x * 2.5", map[string]any{"x": 2.5})),
		okCase("bool variable", withVars("flag ? 'yes' : 'no'", map[string]any{"flag": true})),
		okCase("list variable", withVars("size(xs)", map[string]any{"xs": []any{"a", "b", "c"}})),
		okCase("map variable", withVars("m.a + '!'", map[string]any{"m": map[string]any{"a": "x"}})),
		okCase("dry-run placeholder", expr("1 + 2")).dry(),
		failCase("division by zero", expr("1 / 0"), "division by zero"),
		failCase("syntax error", expr("1 +"), "Syntax error"),
		failCase("undeclared variable", expr("nope + 1"), "undeclared reference"),
		failCase("empty expression", expr(""), "expression is required"),
		failCase("absent expression", map[string]any{}, "expression is required"),
		failCase("non-string expression", map[string]any{"expression": 42}, "expression is required"),
	})
}

func TestParity_GoTemplate(t *testing.T) {
	render := func(tmpl string, data map[string]any) map[string]any {
		in := map[string]any{"template": tmpl}
		if data != nil {
			in["data"] = data
		}
		return in
	}
	tree := func(extra map[string]any, entries ...any) map[string]any {
		// A non-nil slice even when there are no entries: a nil slice is a
		// different input, pinned in TestParity_PinnedDifferences.
		in := map[string]any{"operation": "render-tree", "entries": append([]any{}, entries...)}
		for k, v := range extra {
			in[k] = v
		}
		return in
	}
	entry := func(path, content string) any { return map[string]any{"path": path, "content": content} }

	runWireParityTable(t, gotmplprovider.NewGoTemplateProvider(), parityHostModes, []parityCase{
		okCase("data value", render("Hello {{.name}}!", map[string]any{"name": "World"})),
		okCase("integer data", render("n={{.n}}", map[string]any{"n": 7})),
		okCase("nested data", render("{{.cfg.host}}:{{.cfg.port}}", map[string]any{"cfg": map[string]any{"host": "h", "port": 8080}})),
		okCase("range over list", render("{{range .items}}[{{.}}]{{end}}", map[string]any{"items": []any{"a", "b"}})),
		okCase("conditional on string", render(`{{if eq .env "prod"}}P{{else}}D{{end}}`, map[string]any{"env": "prod"})),
		okCase("template name appears in metadata", map[string]any{"template": "x", "name": "greeting"}),
		okCase("custom delimiters", map[string]any{
			"template": "<% .name %>", "leftDelim": "<%", "rightDelim": "%>",
			"data": map[string]any{"name": "N"},
		}),
		okCase("missing key printed as no value", map[string]any{
			"template": "{{.nope}}", "missingKey": "default", "data": map[string]any{"a": 1},
		}),
		okCase("ignored token passes through", map[string]any{
			"template": "${LITERAL} {{.a}}", "data": map[string]any{"a": 1},
			"ignoredBlocks": []any{map[string]any{"token": "${LITERAL}"}},
		}),
		okCase("render-tree", tree(map[string]any{"data": map[string]any{"x": 1}},
			entry("a.txt", "v={{.x}}"), entry("b/c.txt", "w={{.x}}"))),
		okCase("render-tree per-entry data and raw glob", tree(
			map[string]any{"data": map[string]any{"x": 1}, "rawGlobs": []any{"**/*.raw"}},
			map[string]any{"path": "a.txt", "content": "{{.x}}-{{.y}}", "data": map[string]any{"y": "own"}},
			entry("keep.raw", "{{.untouched}}"),
		)),
		okCase("render-tree fan-out", tree(map[string]any{
			"forEach":      map[string]any{"item": "env", "in": []any{map[string]any{"name": "dev"}, map[string]any{"name": "prod"}}},
			"pathTemplate": "envs/{{.env.name}}/{{.__fileStem}}.txt",
		}, entry("a.txt", "x={{.env.name}}"))),
		okCase("render-tree with no entries", tree(nil)),
		okCase("render-tree skips an entry without content", tree(nil, map[string]any{"path": "dir"})),
		okCase("dry-run render", map[string]any{"template": "Hello {{.name}}", "name": "greeting"}).dry(),
		okCase("dry-run render-tree", tree(nil, entry("a.txt", "x"))).dry(),
		failCase("missing key", render("{{.nope}}", map[string]any{"a": 1}), "map has no entry for key"),
		failCase("template syntax error", map[string]any{"template": "{{"}, "unclosed action"),
		failCase("absent template", map[string]any{}, "template is required"),
		failCase("invalid missingKey", map[string]any{"template": "x", "missingKey": "bogus"}, "invalid missingKey"),
		failCase("unsupported operation", map[string]any{"operation": "nope", "template": "x"}, "unsupported operation"),
		failCase("render-tree without entries", map[string]any{"operation": "render-tree"}, "entries is required"),
		failCase("render-tree entry without path", tree(nil, map[string]any{"content": "x"}), "path is required"),
	})
}

func TestParity_File(t *testing.T) {
	hello := map[string]string{"a.txt": "hello", "data.json": `{"a":1,"b":[1,2]}`, "data.yaml": "k: v\nn: 3\n"}
	op := func(operation, path string, extra map[string]any) map[string]any {
		in := map[string]any{"operation": operation, "path": path}
		for k, v := range extra {
			in[k] = v
		}
		return in
	}

	runWireParityTable(t, fileprovider.NewFileProvider(), parityHostModes, []parityCase{
		okCase("read", op("read", "a.txt", nil)).withFiles(hello),
		okCase("read parsed as json", op("read", "data.json", map[string]any{"parse": "json"})).withFiles(hello),
		okCase("read parsed as yaml", op("read", "data.yaml", map[string]any{"parse": "yaml"})).withFiles(hello),
		okCase("exists", op("exists", "a.txt", nil)).withFiles(hello),
		okCase("does not exist", op("exists", "zzz", nil)).withFiles(hello),
		okCase("write a new file", op("write", "new.txt", map[string]any{"content": "hi"})),
		okCase("write creates parent directories", op("write", "no/such/new.txt", map[string]any{"content": "hi"})),
		okCase("write over an existing file", op("write", "a.txt", map[string]any{"content": "hi", "onConflict": "overwrite"})).withFiles(hello),
		okCase("write identical content skips", op("write", "a.txt", map[string]any{"content": "hello", "onConflict": "skip-unchanged"})).withFiles(hello),
		okCase("merge json", op("merge", "m.json", map[string]any{"content": `{"b":2}`, "format": "json"})).withFiles(map[string]string{"m.json": `{"a":1}`}),
		okCase("delete", op("delete", "a.txt", nil)).withFiles(hello),
		okCase("write-tree", map[string]any{
			"operation": "write-tree", "basePath": "out",
			"entries": []any{map[string]any{"path": "x.txt", "content": "y"}, map[string]any{"path": "d/z.txt", "content": "w"}},
		}),
		okCase("dry-run write", op("write", "new.txt", map[string]any{"content": "hi"})).dry(),
		okCase("dry-run delete", op("delete", "a.txt", nil)).withFiles(hello).dry(),
		okCase("dry-run read", op("read", "a.txt", nil)).withFiles(hello).dry(),
		okCase("dry-run write-tree", map[string]any{
			"operation": "write-tree", "basePath": "out",
			"entries": []any{map[string]any{"path": "x.txt", "content": "y"}},
		}).dry(),
		failCase("read a missing file", op("read", "nope.txt", nil), "file does not exist"),
		failCase("read a directory", op("read", ".", nil), "is a directory"),
		failCase("read below a regular file", op("read", "a.txt/child", nil), "not a directory").withFiles(hello),
		failCase("read with the wrong parser", op("read", "a.txt", map[string]any{"parse": "json"}), "failed to parse").withFiles(hello),
		failCase("write over an existing file by default", op("write", "a.txt", map[string]any{"content": "hi"}), "already exists").withFiles(hello),
		failCase("delete a missing file", op("delete", "nope.txt", nil), "file does not exist"),
		failCase("path escaping the working directory", op("read", "../../../../etc/hostname", map[string]any{"relativeTo": "cwd"}), "outside working directory"),
		failCase("absent operation", map[string]any{"path": "a.txt"}, "operation is required"),
		failCase("unsupported operation", op("frobnicate", "a.txt", nil), "unsupported operation"),
		failCase("absent path", map[string]any{"operation": "read"}, "path is required"),
	})
}

func TestParity_Message(t *testing.T) {
	msg := func(m string, extra map[string]any) map[string]any {
		in := map[string]any{"message": m}
		for k, v := range extra {
			in[k] = v
		}
		return in
	}

	// Action mode is not in this table: with no terminal the plugin form folds
	// what it streamed into the output, which the built-in never does. That
	// difference is pinned in TestParity_PinnedDifferences.
	runWireParityTable(t, messageprovider.NewMessageProvider(), []parityHostMode{parityModeUnary, parityModeStream}, []parityCase{
		okCase("info", msg("hello", nil)),
		okCase("success", msg("done", map[string]any{"type": "success"})),
		okCase("warning", msg("careful", map[string]any{"type": "warning"})),
		okCase("error", msg("failed", map[string]any{"type": "error"})),
		okCase("debug", msg("detail", map[string]any{"type": "debug"})),
		okCase("plain", msg("plain text", map[string]any{"type": "plain"})),
		okCase("raw", msg("raw text", map[string]any{"type": "raw"})),
		okCase("label", msg("m", map[string]any{"label": "build"})),
		okCase("custom style", msg("m", map[string]any{"style": map[string]any{"color": "#112233", "bold": true, "icon": "*"}})),
		okCase("standard error destination", msg("to stderr", map[string]any{"destination": "stderr"})),
		okCase("no trailing newline", msg("m", map[string]any{"newline": false})),
		okCase("data as json", map[string]any{"data": map[string]any{"a": 1, "b": []any{"x"}}, "format": "json"}),
		okCase("data as yaml", map[string]any{"data": map[string]any{"a": "x"}, "format": "yaml"}),
		okCase("data as table", map[string]any{"data": []any{map[string]any{"k": "v"}}, "format": "table"}),
		okCase("dry-run", msg("hello", nil)).dry(),
		failCase("data and message together", map[string]any{"message": "a", "data": map[string]any{}}, "mutually exclusive"),
		failCase("neither data nor message", map[string]any{}, "either 'data' or 'message'"),
		failCase("empty message", msg("", nil), "non-empty string"),
		failCase("data-only field without data", msg("m", map[string]any{"format": "json"}), "requires 'data'"),
		failCase("message over the length limit", msg(strings.Repeat("x", 9000), nil), "exceeds maximum length"),
		failCase("style with raw type", msg("m", map[string]any{"type": "raw", "style": map[string]any{"bold": true}}), "not supported with type: raw"),
	})
}

// parityScanContext builds the context the dependency-graph builder injects into a
// provider's inputs.
func parityScanContext(hasData bool, dataKeys []string, complete bool, aliases ...string) gotmpl.DepScanContext {
	keys := map[string]bool{}
	for _, k := range dataKeys {
		keys[k] = true
	}
	as := map[string]bool{}
	for _, a := range aliases {
		as[a] = true
	}
	return gotmpl.DepScanContext{HasDataInput: hasData, DataKeys: keys, DataKeysComplete: complete, Aliases: as}
}

func TestParity_Dependencies(t *testing.T) {
	type depCase struct {
		name   string
		inputs map[string]any
		want   []string
	}
	run := func(t *testing.T, p provider.Provider, cases []depCase) {
		t.Helper()
		wrapped := newParityWrapper(t, p)
		require.NotNil(t, p.Descriptor().ExtractDependencies, "provider must declare dependency extraction")
		require.NotNil(t, wrapped.Descriptor().ExtractDependencies, "the wire must carry the declaration")

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				want := parityDependencies(p, tc.inputs)
				got := parityDependencies(wrapped, tc.inputs)
				assert.Equal(t, tc.want, want, "built-in")
				assert.Equal(t, want, got, "plugin")
			})
		}
	}

	t.Run("go-template", func(t *testing.T) {
		tmpl := func(s string, scan *gotmpl.DepScanContext, extra map[string]any) map[string]any {
			in := map[string]any{"template": s}
			if scan != nil {
				in[gotmpl.DepScanContextKey] = *scan
			}
			for k, v := range extra {
				in[k] = v
			}
			return in
		}
		ctx := func(c gotmpl.DepScanContext) *gotmpl.DepScanContext { return &c }

		run(t, gotmplprovider.NewGoTemplateProvider(), []depCase{
			{"explicit resolver reference", tmpl("Hello {{ ._.name }}", ctx(parityScanContext(false, nil, false)), nil), []string{"name"}},
			{"bare field with no data input", tmpl("Hello {{ .name }}", ctx(parityScanContext(false, nil, false)), nil), []string{"name"}},
			{"bare field named by a data key", tmpl("{{ .name }}", ctx(parityScanContext(true, []string{"name"}, true)),
				map[string]any{"data": map[string]any{"name": "x"}}), []string{}},
			{"forEach alias is not a dependency", tmpl("{{ .item }}", ctx(parityScanContext(false, nil, false, "item")), nil), []string{}},
			{"forEach alias beside a real reference", tmpl("{{ .item.name }} {{ .env }}", ctx(parityScanContext(false, nil, false, "item")), nil), []string{"env"}},
			{"alias is a dependency without the scan context", tmpl("{{ .item }}", nil, nil), []string{"item"}},
			{"dynamic data keys skip bare fields", tmpl("{{ .anything }} {{ ._.token }}", ctx(parityScanContext(true, nil, false)), nil), []string{"token"}},
			{"resolver reference in a data wrapper", tmpl("x", nil, map[string]any{"data": map[string]any{"rslvr": "cfg"}}), []string{"cfg"}},
			{"expression in a data wrapper", tmpl("x", nil, map[string]any{"data": map[string]any{"expr": "_.cfg.host"}}), []string{"cfg"}},
			{"custom delimiters", tmpl("<% ._.name %>", nil, map[string]any{"leftDelim": "<%", "rightDelim": "%>"}), []string{"name"}},
			{"render-tree entry content", map[string]any{
				"operation": "render-tree",
				"entries":   []any{map[string]any{"path": "a", "content": "{{ ._.zed }}"}},
			}, []string{"zed"}},
			{"render-tree entries from a resolver", map[string]any{
				"operation": "render-tree",
				"entries":   map[string]any{"rslvr": "files"},
			}, []string{"files"}},
			{"no references", tmpl("static text", ctx(parityScanContext(false, nil, false)), nil), []string{}},
		})
	})

	t.Run("cel", func(t *testing.T) {
		expr := func(e string) map[string]any { return map[string]any{"expression": e} }

		run(t, celprovider.NewCelProvider(), []depCase{
			{"two resolvers", expr("_.a + _.b"), []string{"a", "b"}},
			{"field of a resolver", expr("_.cfg.host"), []string{"cfg"}},
			{"macro over a resolver", expr("_.items.map(i, i.name)"), []string{"items"}},
			{"no references", expr("1 + 2"), []string{}},
			{"expression that does not parse", expr("1 +"), []string{}},
			{"absent expression", map[string]any{}, []string{}},
		})
	})
}

func TestParity_Descriptors(t *testing.T) {
	for _, p := range []provider.Provider{
		staticprovider.New(),
		gotmplprovider.NewGoTemplateProvider(),
		fileprovider.NewFileProvider(),
		messageprovider.NewMessageProvider(),
		celprovider.NewCelProvider(),
	} {
		name := p.Descriptor().Name
		t.Run(name, func(t *testing.T) {
			wrapped := newParityWrapper(t, p)
			builtIn, plugin := p.Descriptor(), wrapped.Descriptor()

			// The descriptor is everything the registry, the schema validator and
			// the help output read, including the schemas, the sensitive fields
			// and the write operations.
			assert.Equal(t, parityCanonicalize(t, builtIn), parityCanonicalize(t, plugin))
			assert.Equal(t, builtIn.SensitiveFields, plugin.SensitiveFields)
			assert.Equal(t, builtIn.ExtractDependencies != nil, plugin.ExtractDependencies != nil, "dependency extraction declared")
			assert.NotNil(t, plugin.WhatIf, "the wrapper always routes WhatIf to the plugin")
			assert.Nil(t, plugin.Decode, "Decode cannot cross the wire")
		})
	}
}
