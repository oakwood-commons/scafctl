// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"
	"text/template"
	"time"

	"github.com/Masterminds/semver/v3"
	sdkauth "github.com/oakwood-commons/scafctl-plugin-sdk/auth"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	sdkprovider "github.com/oakwood-commons/scafctl-plugin-sdk/provider"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin/internal/providerplugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/celprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/fileprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/gotmplprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/messageprovider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// parityFuncProvider is a provider whose behavior is a function, for the behavior no
// reference provider exhibits.
type parityFuncProvider struct {
	desc provider.Descriptor
	run  func(ctx context.Context, input any) (*provider.Output, error)
}

func newParityFuncProvider(name string, run func(ctx context.Context, input any) (*provider.Output, error)) *parityFuncProvider {
	return &parityFuncProvider{
		desc: provider.Descriptor{
			Name:        name,
			APIVersion:  "v1",
			Version:     semver.MustParse("1.0.0"),
			Description: "Provider used by the parity tests",
			Category:    "test",
		},
		run: run,
	}
}

func (f *parityFuncProvider) Descriptor() *provider.Descriptor { return &f.desc }

func (f *parityFuncProvider) Execute(ctx context.Context, input any) (*provider.Output, error) {
	return f.run(ctx, input)
}

// parityTypeOf names the Go type of v.
func parityTypeOf(v any) string { return fmt.Sprintf("%T", v) }

// parityDataMap returns out.Data as a map, failing the test if it is anything else.
func parityDataMap(t testing.TB, out *provider.Output) map[string]any {
	t.Helper()
	require.NotNil(t, out)
	m, ok := out.Data.(map[string]any)
	require.True(t, ok, "Output.Data is %T, not a map", out.Data)
	return m
}

// TestParity_PinnedDifferences pins every known difference between a provider
// run built in and the same provider run as a plugin. Each subtest backs one row
// of docs/design/plugin-provider-parity.md and asserts what BOTH forms do today.
//
// A difference is either "by design" (a property of the wire, kept on purpose)
// or "filed" (a gap this change documents and leaves for its owner). When a
// subtest starts failing, a difference has closed or a new one has opened:
// update the row and the assertion together.
func TestParity_PinnedDifferences(t *testing.T) {
	ctx := context.Background()

	// Known gap in the SDK plugin server: it decodes request inputs into generic
	// values without preserving integers, so every number arrives as a float64.
	t.Run("D1 input numbers arrive as float64", func(t *testing.T) {
		probe := newParityFuncProvider("typeprobe", func(_ context.Context, input any) (*provider.Output, error) {
			in, _ := input.(map[string]any)
			v := in["v"]
			data := map[string]any{"type": parityTypeOf(v), "inner": ""}
			switch c := v.(type) {
			case map[string]any:
				if n, ok := c["n"]; ok {
					data["inner"] = parityTypeOf(n)
				}
			case []any:
				if len(c) > 0 {
					data["inner"] = parityTypeOf(c[0])
				}
			}
			return &provider.Output{Data: data}, nil
		})
		wrapped := newParityWrapper(t, probe)

		tests := []struct {
			name            string
			value           any
			builtIn, plugin string

			// builtInInner and pluginInner name the type of the first element of
			// a collection value, when the case is about the element.
			builtInInner, pluginInner string
		}{
			{name: "int", value: 42, builtIn: "int", plugin: "float64"},
			{name: "int64", value: int64(42), builtIn: "int64", plugin: "float64"},
			{name: "float", value: 1.5, builtIn: "float64", plugin: "float64"},
			{name: "integral float", value: 3.0, builtIn: "float64", plugin: "float64"},
			{name: "string", value: "s", builtIn: "string", plugin: "string"},
			{name: "bool", value: true, builtIn: "bool", plugin: "bool"},
			{name: "nil", value: nil, builtIn: "<nil>", plugin: "<nil>"},
			{
				name: "string slice", value: []string{"a"},
				builtIn: "[]string", plugin: "[]interface {}", pluginInner: "string",
			},
			{
				name: "int slice", value: []int{1},
				builtIn: "[]int", plugin: "[]interface {}", pluginInner: "float64",
			},
			{name: "string map", value: map[string]string{"k": "v"}, builtIn: "map[string]string", plugin: "map[string]interface {}"},
			{
				name: "int in a map", value: map[string]any{"n": 1},
				builtIn: "map[string]interface {}", plugin: "map[string]interface {}",
				builtInInner: "int", pluginInner: "float64",
			},
			{
				name: "int in a slice", value: []any{1},
				builtIn: "[]interface {}", plugin: "[]interface {}",
				builtInInner: "int", pluginInner: "float64",
			},
			{name: "time", value: time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC), builtIn: "time.Time", plugin: "string"},
			{name: "bytes", value: []byte("abc"), builtIn: "[]uint8", plugin: "string"},
			{name: "typed nil slice", value: []string(nil), builtIn: "[]string", plugin: "<nil>"},
			{name: "typed nil map", value: map[string]string(nil), builtIn: "map[string]string", plugin: "<nil>"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				in := map[string]any{"v": tt.value}
				builtInOut, err := probe.Execute(ctx, in)
				require.NoError(t, err)
				pluginOut, err := wrapped.Execute(ctx, in)
				require.NoError(t, err)

				builtInData, pluginData := parityDataMap(t, builtInOut), parityDataMap(t, pluginOut)
				assert.Equal(t, tt.builtIn, builtInData["type"], "built-in")
				assert.Equal(t, tt.plugin, pluginData["type"], "plugin")
				assert.Equal(t, tt.builtInInner, builtInData["inner"], "built-in element")
				assert.Equal(t, tt.pluginInner, pluginData["inner"], "plugin element")
			})
		}
	})

	// The visible consequences of float64 inputs. An integer given to CEL or a
	// template is a double in the plugin form, which those engines do not mix with
	// integers.
	t.Run("D1 integers given to CEL and templates behave as doubles", func(t *testing.T) {
		t.Run("cel arithmetic", func(t *testing.T) {
			p := celprovider.NewCelProvider()
			in := map[string]any{"expression": "x * 3", "variables": map[string]any{"x": 2}}
			want, got := parityRunBoth(ctx, p, newParityWrapper(t, p), in)

			require.NoError(t, want.err)
			assert.Equal(t, parityCanonicalize(t, 6), parityCanonicalize(t, want.out.Data))
			require.Error(t, got.err)
			assert.Contains(t, got.err.Error(), "no such overload")
		})

		t.Run("template integer comparison", func(t *testing.T) {
			p := gotmplprovider.NewGoTemplateProvider()
			in := map[string]any{
				"template": `{{if eq .n 7}}yes{{else}}no{{end}}`,
				"data":     map[string]any{"n": 7},
			}
			want, got := parityRunBoth(ctx, p, newParityWrapper(t, p), in)

			require.NoError(t, want.err)
			assert.Equal(t, "yes", want.out.Data)
			require.Error(t, got.err)
			assert.Contains(t, got.err.Error(), "incompatible types for comparison")
		})

		t.Run("WhatIf text of an integer of a million or more", func(t *testing.T) {
			p := staticprovider.New()
			wrapped := newParityWrapper(t, p)
			in := map[string]any{"value": 1000000}

			assert.Equal(t, "Would return static value: 1000000", parityWhatIf(ctx, p, in))
			assert.Equal(t, "Would return static value: 1e+06", parityWhatIf(ctx, wrapped, in))
		})
	})

	// The same decoding loses integers that float64 cannot hold.
	t.Run("D2 integers beyond float64 precision change value", func(t *testing.T) {
		p := staticprovider.New()
		wrapped := newParityWrapper(t, p)

		tests := []struct {
			name            string
			value           any
			builtIn, plugin json.Number
		}{
			{"one past 2^53", int64(1<<53 + 1), "9007199254740993", "9007199254740992"},
			{"largest uint64", uint64(math.MaxUint64), "18446744073709551615", "18446744073709552000"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				want, got := parityRunBoth(ctx, p, wrapped, map[string]any{"value": tt.value})
				require.NoError(t, want.err)
				require.NoError(t, got.err)
				assert.Equal(t, map[string]any{"data": tt.builtIn}, parityCanonicalize(t, want.out))
				assert.Equal(t, map[string]any{"data": tt.plugin}, parityCanonicalize(t, got.out))
			})
		}
	})

	// By design the wire is JSON, so a value comes back as one of the JSON
	// types. parityCanonicalize hides this; these are the exact types.
	t.Run("D3 output values come back as JSON types", func(t *testing.T) {
		p := staticprovider.New()
		wrapped := newParityWrapper(t, p)

		tests := []struct {
			name            string
			value           any
			builtIn, plugin string
		}{
			{"int", 42, "int", "int64"},
			{"int64", int64(42), "int64", "int64"},
			{"float", 1.5, "float64", "float64"},
			{"integral float", 3.0, "float64", "int64"},
			{"largest uint64", uint64(math.MaxUint64), "uint64", "float64"},
			{"string", "s", "string", "string"},
			{"string slice", []string{"a"}, "[]string", "[]interface {}"},
			{"int slice", []int{1}, "[]int", "[]interface {}"},
			{"string map", map[string]string{"k": "v"}, "map[string]string", "map[string]interface {}"},
			{"time", time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC), "time.Time", "string"},
			{"bytes", []byte("abc"), "[]uint8", "string"},
			{"typed nil slice", []string(nil), "[]string", "<nil>"},
		}
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				want, got := parityRunBoth(ctx, p, wrapped, map[string]any{"value": tt.value})
				require.NoError(t, want.err)
				require.NoError(t, got.err)
				assert.Equal(t, tt.builtIn, parityTypeOf(want.out.Data), "built-in")
				assert.Equal(t, tt.plugin, parityTypeOf(got.out.Data), "plugin")
			})
		}

		t.Run("numbers nested in a value are int64 or float64", func(t *testing.T) {
			_, got := parityRunBoth(ctx, p, wrapped, map[string]any{"value": map[string]any{"n": 1, "f": 1.5, "l": []any{2}}})
			require.NoError(t, got.err)
			data, ok := got.out.Data.(map[string]any)
			require.True(t, ok)
			assert.Equal(t, int64(1), data["n"])
			assert.Equal(t, 1.5, data["f"])
			assert.Equal(t, []any{int64(2)}, data["l"])
		})
	})

	// JSON has no NaN or infinity, so neither can be sent or received.
	t.Run("D4 NaN and infinity cannot cross the wire", func(t *testing.T) {
		t.Run("as an input", func(t *testing.T) {
			p := staticprovider.New()
			for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
				want, got := parityRunBoth(ctx, p, newParityWrapper(t, p), map[string]any{"value": v})
				require.NoError(t, want.err)
				require.Error(t, got.err)
				assert.Contains(t, got.err.Error(), "failed to encode input")
			}
		})

		t.Run("as an output", func(t *testing.T) {
			p := celprovider.NewCelProvider()
			want, got := parityRunBoth(ctx, p, newParityWrapper(t, p), map[string]any{"expression": "double('NaN')"})
			require.NoError(t, want.err)
			require.Error(t, got.err)
			assert.Contains(t, got.err.Error(), "failed to encode output")
		})
	})

	// A nil slice or map is JSON null, which providers that tell null from an
	// empty collection read as an absent value.
	t.Run("D5 a typed nil collection is null", func(t *testing.T) {
		t.Run("go-template render-tree with nil entries", func(t *testing.T) {
			p := gotmplprovider.NewGoTemplateProvider()
			in := map[string]any{"operation": "render-tree", "entries": []any(nil)}
			want, got := parityRunBoth(ctx, p, newParityWrapper(t, p), in)

			require.NoError(t, want.err, "in process a nil slice is an empty list")
			assert.Empty(t, want.out.Data)
			require.Error(t, got.err, "over the wire it is null, which counts as absent")
			assert.Contains(t, got.err.Error(), "entries is required")
		})

		t.Run("WhatIf text", func(t *testing.T) {
			p := staticprovider.New()
			wrapped := newParityWrapper(t, p)
			tests := []struct {
				name            string
				value           any
				builtIn, plugin string
			}{
				{"nil slice", []string(nil), "Would return static value: []", "Would return static value: <nil>"},
				{"nil map", map[string]any(nil), "Would return static value: map[]", "Would return static value: <nil>"},
				{"bytes", []byte("abc"), "Would return static value: [97 98 99]", "Would return static value: YWJj"},
				{
					"time", time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC),
					"Would return static value: 2024-01-02 03:04:05 +0000 UTC", "Would return static value: 2024-01-02T03:04:05Z",
				},
			}
			for _, tt := range tests {
				in := map[string]any{"value": tt.value}
				assert.Equal(t, tt.builtIn, parityWhatIf(ctx, p, in), tt.name+" built-in")
				assert.Equal(t, tt.plugin, parityWhatIf(ctx, wrapped, in), tt.name+" plugin")
			}
		})
	})

	// The wire cannot tell a nil output from an empty one.
	t.Run("D6 a nil output becomes an empty output", func(t *testing.T) {
		p := newParityFuncProvider("niloutput", func(context.Context, any) (*provider.Output, error) { return nil, nil })
		wrapped := newParityWrapper(t, p)

		for _, mode := range parityHostModes {
			t.Run(mode.name, func(t *testing.T) {
				base, _ := mode.apply(ctx)
				want, got := parityRunBoth(base, p, wrapped, map[string]any{})
				require.NoError(t, want.err)
				require.NoError(t, got.err)
				assert.Nil(t, want.out)
				require.NotNil(t, got.out)
				assert.Nil(t, got.out.Data)
			})
		}
	})

	t.Run("D7 context values the request does not carry", func(t *testing.T) {
		pinContextForwarding(t)
	})

	// Only the error text crosses the wire, not the error chain.
	t.Run("D8 the error chain does not cross the wire", func(t *testing.T) {
		p := fileprovider.NewFileProvider()
		wrapped := newParityWrapper(t, p)
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "bad.json"), []byte("{not json"), 0o600))
		in := map[string]any{"operation": "read", "path": "bad.json", "parse": "json"}
		base := provider.WithWorkingDirectory(ctx, dir)
		want, got := parityRunBoth(base, p, wrapped, in)

		require.Error(t, want.err)
		require.Error(t, got.err)
		assert.Equal(t, parityErrorText("file", want.err), parityErrorText("file", got.err), "the text is the same")

		var inProcess, overTheWire *json.SyntaxError
		assert.True(t, errors.As(want.err, &inProcess), "in process the cause is a *json.SyntaxError")
		assert.False(t, errors.As(got.err, &overTheWire), "over the wire only its text is left")
	})

	// The wrapper scrubs tracked secrets from what a plugin returns, as defense
	// in depth. A built-in's own output is scrubbed later by the executor and the
	// display layer.
	t.Run("D9 tracked secrets are scrubbed from plugin errors and warnings", func(t *testing.T) {
		tracker := redact.NewTracker()
		tracker.Track("s3cr3t")
		rctx := redact.WithTracker(ctx, tracker)

		t.Run("error text", func(t *testing.T) {
			p := fileprovider.NewFileProvider()
			base := provider.WithWorkingDirectory(rctx, t.TempDir())
			in := map[string]any{"operation": "read", "path": "s3cr3t.txt"}
			want, got := parityRunBoth(base, p, newParityWrapper(t, p), in)

			require.Error(t, want.err)
			require.Error(t, got.err)
			assert.Contains(t, want.err.Error(), "s3cr3t")
			assert.NotContains(t, got.err.Error(), "s3cr3t")
			assert.Contains(t, got.err.Error(), redact.RedactedPlaceholder)
		})

		t.Run("warnings", func(t *testing.T) {
			p := gotmplprovider.NewGoTemplateProvider()
			in := map[string]any{
				"operation": "render-tree",
				"entries":   []any{map[string]any{"path": "s3cr3t.bin"}},
			}
			want, got := parityRunBoth(rctx, p, newParityWrapper(t, p), in)

			require.NoError(t, want.err)
			require.NoError(t, got.err)
			assert.Equal(t, []string{"skipped s3cr3t.bin: no string content"}, want.out.Warnings)
			assert.Equal(t, []string{"skipped " + redact.RedactedPlaceholder + ".bin: no string content"}, got.out.Warnings)
		})
	})

	// Known gap in the SDK plugin server: it sends only the error text, so a
	// plugin built with the SDK cannot give the host an exit code.
	t.Run("D10 exit codes from an SDK-built plugin are dropped", func(t *testing.T) {
		coded := newParityFuncProvider("coded", func(context.Context, any) (*provider.Output, error) {
			return nil, exitcode.WithCode(errors.New("boom"), exitcode.ValidationFailed)
		})
		wrapped := newParityWrapper(t, coded)

		for _, mode := range []parityHostMode{parityModeUnary, parityModeStream} {
			t.Run(mode.name, func(t *testing.T) {
				base, _ := mode.apply(ctx)
				want, got := parityRunBoth(base, coded, wrapped, map[string]any{})

				require.Error(t, want.err)
				require.Error(t, got.err)
				assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(want.err), "built-in")
				assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(got.err), "plugin: the SDK server drops the code")
				assert.Equal(t, "boom", parityErrorText("coded", got.err), "the text survives")
			})
		}

		// The loss is in the SDK server. This repository's own test server does
		// send the code, which is why it must not stand in for a real plugin.
		t.Run("the test-only server in this package keeps the code", func(t *testing.T) {
			adapter := providerplugin.New(coded)
			client := parityServeWith(t, func(srv *grpc.Server) {
				proto.RegisterPluginServiceServer(srv, &GRPCServer{Impl: adapter})
			})
			w, err := NewProviderWrapper(NewClientFromPlugin(client, "coded"), "coded")
			require.NoError(t, err)

			_, execErr := w.Execute(ctx, map[string]any{})
			require.Error(t, execErr)
			assert.Equal(t, exitcode.ValidationFailed, exitcode.GetCode(execErr))
		})
	})

	// A plugin that finds no dependencies returns an empty list, which arrives
	// as no list. The graph builder reads "no list" as "extraction failed" and
	// falls back to generic extraction.
	t.Run("D11 an empty dependency list arrives as no list", func(t *testing.T) {
		p := celprovider.NewCelProvider()
		wrapped := newParityWrapper(t, p)
		inputs := map[string]any{"expression": "1 + 2"}

		builtIn := p.Descriptor().ExtractDependencies(inputs)
		overTheWire := wrapped.Descriptor().ExtractDependencies(inputs)
		assert.NotNil(t, builtIn, "a built-in says: handled, nothing found")
		assert.Empty(t, builtIn)
		assert.Nil(t, overTheWire, "a plugin's answer reads as: extraction failed")
	})

	// A failed extraction call is logged and answered with no list, so the graph
	// builder falls back to generic extraction.
	t.Run("D12 a failed extraction call falls back to generic extraction", func(t *testing.T) {
		mock := &MockProviderPlugin{
			descriptors: map[string]*provider.Descriptor{
				"test": {
					Name: "test", APIVersion: "v1", Version: semver.MustParse("1.0.0"),
					ExtractDependencies: func(map[string]any) []string { return []string{"never"} },
				},
			},
			extractDepsFunc: func(context.Context, string, map[string]any) ([]string, error) {
				return nil, errors.New("extraction failed")
			},
		}
		w, err := NewProviderWrapper(NewClientFromPlugin(mock, "test"), "test")
		require.NoError(t, err)

		assert.Nil(t, w.Descriptor().ExtractDependencies(map[string]any{}))
	})

	// With no terminal and no capture sink, a plugin's streamed output is folded
	// into the output as stdout and stderr. A built-in message provider writes
	// nothing without a terminal, so its output has no such keys. With a sink the
	// output stays clean and the sink holds the text.
	t.Run("D13 streamed output is folded into action output", func(t *testing.T) {
		p := messageprovider.NewMessageProvider()
		wrapped := newParityWrapper(t, p)
		in := map[string]any{"message": "hello", "type": "success"}
		action := provider.WithExecutionMode(ctx, provider.CapabilityAction)

		t.Run("without a capture sink", func(t *testing.T) {
			want, got := parityRunBoth(action, p, wrapped, in)
			require.NoError(t, want.err)
			require.NoError(t, got.err)
			assert.Equal(t, map[string]any{"success": true, "message": "hello"}, parityDataMap(t, want.out))
			assert.Equal(t, map[string]any{"success": true, "message": "hello", "stdout": "\u2705 hello\n"}, parityDataMap(t, got.out))
			assert.False(t, got.out.Streamed)
		})

		t.Run("with a capture sink the output stays clean and the sink holds the text", func(t *testing.T) {
			builtInSink, pluginSink := &provider.CapturedStreamSink{}, &provider.CapturedStreamSink{}
			want, err := p.Execute(provider.WithCapturedStreamSink(action, builtInSink), in)
			require.NoError(t, err)
			got, err := wrapped.Execute(provider.WithCapturedStreamSink(action, pluginSink), in)
			require.NoError(t, err)

			assert.Equal(t, parityDataMap(t, want), parityDataMap(t, got))
			assert.True(t, builtInSink.Logs().Empty())
			assert.Equal(t, provider.CapturedStreamLogs{Stdout: "\u2705 hello\n"}, pluginSink.Logs())
		})
	})
}

// pinContextForwarding pins which values of the execution context reach a
// plugin. The request carries a fixed set; everything else a built-in provider
// can read from its context is absent in the plugin form. That is deliberate:
// the engine resolves every value reference before the call, and a side channel
// would let a plugin read resolver data its input schema never declared.
func pinContextForwarding(t *testing.T) {
	t.Helper()

	probe := newParityFuncProvider("ctxprobe", func(ctx context.Context, _ any) (*provider.Output, error) {
		mode, _ := provider.ExecutionModeFromContext(ctx)
		workingDir, _ := provider.WorkingDirectoryFromContext(ctx)
		outputDir, _ := provider.OutputDirectoryFromContext(ctx)
		strategy, _ := provider.ConflictStrategyFromContext(ctx)
		backup, _ := provider.BackupFromContext(ctx)
		params, _ := provider.ParametersFromContext(ctx)
		resolverCtx, _ := provider.ResolverContextFromContext(ctx)
		invoking, invokingSet := provider.InvokingDirectoryFromContext(ctx)
		solutionDir, _ := provider.SolutionDirectoryFromContext(ctx)
		scalarType, _ := provider.DeclaredScalarTypeFromContext(ctx)
		_, hasBinder := provider.TemplateFuncBinderFromContext(ctx)
		_, hasStreams := provider.IOStreamsFromContext(ctx)

		// Per-execution settings and the authentication profile each have a host
		// accessor and a separate SDK accessor; the SDK server sets the latter.
		executionSettings, _ := provider.ExecutionSettingsFromContext(ctx)
		sdkSettings, _ := sdkprovider.SettingsFromContext(ctx)

		data := map[string]any{
			"executionSettings": executionSettings,
			"sdkSettings":       sdkSettings,
			"authProfile":       auth.ProfileFromContext(ctx),
			"sdkAuthProfile":    sdkauth.ProfileFromContext(ctx),
			"dryRun":            provider.DryRunFromContext(ctx),
			"executionMode":     string(mode),
			"workingDirectory":  workingDir,
			"outputDirectory":   outputDir,
			"conflictStrategy":  strategy,
			"backup":            backup,
			"parameters":        params,
			"resolverContext":   resolverCtx,
			"invokingSet":       invokingSet,
			"invokingDir":       invoking,
			"solutionDir":       solutionDir,
			"scalarType":        scalarType,
			"templateBinder":    hasBinder,
			"preResolved":       provider.PreResolvedInputsFromContext(ctx),
			"secretProperties":  provider.SecretPropertiesFromContext(ctx),
			"ioStreams":         hasStreams,
		}
		if iter, ok := provider.IterationContextFromContext(ctx); ok {
			data["iteration"] = map[string]any{
				"item": iter.Item, "index": iter.Index, "itemAlias": iter.ItemAlias, "indexAlias": iter.IndexAlias,
			}
		}
		if meta, ok := provider.SolutionMetadataFromContext(ctx); ok {
			data["solution"] = map[string]any{"name": meta.Name, "version": meta.Version}
		}
		return &provider.Output{Data: data}, nil
	})
	wrapped := newParityWrapper(t, probe)

	ctx := context.Background()
	ctx = provider.WithDryRun(ctx, true)
	// Not the action mode: that makes the wrapper stream, and the adapter then
	// hands the provider capture streams the request never carried.
	ctx = provider.WithExecutionMode(ctx, provider.CapabilityFrom)
	ctx = provider.WithWorkingDirectory(ctx, "/work")
	ctx = provider.WithOutputDirectory(ctx, "/out")
	ctx = provider.WithConflictStrategy(ctx, "skip-unchanged")
	ctx = provider.WithBackup(ctx, true)
	ctx = provider.WithParameters(ctx, map[string]any{"env": "prod"})
	ctx = provider.WithIterationContext(ctx, &provider.IterationContext{Item: "i", Index: 2, ItemAlias: "it", IndexAlias: "ix"})
	ctx = provider.WithSolutionMetadata(ctx, &provider.SolutionMeta{Name: "sol", Version: "1.2.3"})
	ctx = provider.WithResolverContext(ctx, map[string]any{"name": "scafctl"})
	ctx = provider.WithInvokingDirectory(ctx, "/invoked")
	ctx = provider.WithSolutionDirectory(ctx, "/solution")
	ctx = provider.WithDeclaredScalarType(ctx, "int")
	ctx = provider.WithTemplateFuncBinder(ctx, parityNoFuncs{})
	ctx = provider.WithPreResolvedInputs(ctx)
	ctx = provider.WithSecretProperties(ctx, map[string]bool{"token": true})
	ctx = provider.WithExecutionSettings(ctx, map[string]json.RawMessage{"region": json.RawMessage(`"eu"`)})
	ctx = auth.WithProfile(ctx, "work")

	want, got := parityRunBoth(ctx, probe, wrapped, map[string]any{})
	require.NoError(t, want.err)
	require.NoError(t, got.err)

	carried := map[string]any{
		"dryRun":           true,
		"executionMode":    "from",
		"workingDirectory": "/work",
		"outputDirectory":  "/out",
		"conflictStrategy": "skip-unchanged",
		"backup":           true,
		"parameters":       map[string]any{"env": "prod"},
		"iteration":        map[string]any{"item": "i", "index": 2, "itemAlias": "it", "indexAlias": "ix"},
		"solution":         map[string]any{"name": "sol", "version": "1.2.3"},
	}
	withheld := map[string]any{
		"resolverContext":  map[string]any{"name": "scafctl"},
		"invokingSet":      true,
		"invokingDir":      "/invoked",
		"solutionDir":      "/solution",
		"scalarType":       "int",
		"templateBinder":   true,
		"preResolved":      true,
		"secretProperties": map[string]bool{"token": true},
	}
	absent := map[string]any{
		"resolverContext":  nil,
		"invokingSet":      false,
		"invokingDir":      "",
		"solutionDir":      "",
		"scalarType":       "",
		"templateBinder":   false,
		"preResolved":      false,
		"secretProperties": nil,
	}

	builtInWant, pluginWant := map[string]any{"ioStreams": false}, map[string]any{"ioStreams": false}
	for k, v := range carried {
		builtInWant[k], pluginWant[k] = v, v
	}
	for k, v := range withheld {
		builtInWant[k] = v
	}
	for k, v := range absent {
		pluginWant[k] = v
	}

	// The request carries the settings and the profile, but the SDK server hands
	// them to the plugin through the SDK's accessors, not the host's.
	builtInWant["executionSettings"] = map[string]any{"region": "eu"}
	builtInWant["sdkSettings"] = nil
	builtInWant["authProfile"] = "work"
	builtInWant["sdkAuthProfile"] = ""
	pluginWant["executionSettings"] = nil
	pluginWant["sdkSettings"] = map[string]any{"region": "eu"}
	pluginWant["authProfile"] = ""
	pluginWant["sdkAuthProfile"] = "work"

	assert.Equal(t, parityCanonicalize(t, builtInWant), parityCanonicalize(t, want.out.Data), "built-in sees every value")
	assert.Equal(t, parityCanonicalize(t, pluginWant), parityCanonicalize(t, got.out.Data), "plugin sees only what the request carries")

	// A solution directory is not carried as such, but it stands in for the
	// working directory when none is set, so relative paths resolve alike.
	t.Run("the solution directory stands in for an absent working directory", func(t *testing.T) {
		solOnly := provider.WithSolutionDirectory(context.Background(), "/solution")
		builtIn, overTheWire := parityRunBoth(solOnly, probe, wrapped, map[string]any{})
		require.NoError(t, builtIn.err)
		require.NoError(t, overTheWire.err)
		assert.Equal(t, "", parityDataMap(t, builtIn.out)["workingDirectory"])
		assert.Equal(t, "/solution", parityDataMap(t, overTheWire.out)["workingDirectory"])

		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "a.txt"), []byte("hello"), 0o600))
		files := fileprovider.NewFileProvider()
		fileCtx := provider.WithSolutionDirectory(context.Background(), dir)
		in := map[string]any{"operation": "read", "path": "a.txt"}
		fileWant, fileGot := parityRunBoth(fileCtx, files, newParityWrapper(t, files), in)
		requireParity(t, "file", fileWant, fileGot)
		require.NoError(t, fileGot.err, "the same relative path resolves in both forms")
	})
}

// parityNoFuncs is a template function binder with nothing to bind.
type parityNoFuncs struct{}

func (parityNoFuncs) Bind(context.Context) template.FuncMap { return nil }
func (parityNoFuncs) Fingerprint() string                   { return "" }
