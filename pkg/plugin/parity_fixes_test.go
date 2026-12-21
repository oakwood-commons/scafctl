// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin/staticprovider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
)

// parityWaitTimeout bounds how long a test waits for a call that is expected to end
// promptly. It is far above what the calls take and far below the extraction
// timeout the tests are checking.
const parityWaitTimeout = 5 * time.Second

func TestWhatIfInputs(t *testing.T) {
	t.Parallel()

	type named struct {
		Value string `json:"value"`
	}
	type counts struct {
		Small int64   `json:"small"`
		Big   int64   `json:"big"`
		Least int64   `json:"least"`
		Huge  uint64  `json:"huge"`
		Ratio float64 `json:"ratio"`
	}
	// The first integer a float64 cannot hold.
	const beyondFloat64 = int64(1)<<53 + 1
	var nilMap map[string]string
	var nilPointer *named

	tests := []struct {
		name   string
		in     any
		want   map[string]any
		wantOK bool
	}{
		{name: "nil", in: nil, wantOK: true},
		{name: "map[string]any", in: map[string]any{"value": "x"}, want: map[string]any{"value": "x"}, wantOK: true},
		{name: "map with a value that cannot be marshaled is passed on", in: map[string]any{"f": 1}, want: map[string]any{"f": 1}, wantOK: true},
		{name: "map[string]string", in: map[string]string{"value": "x"}, want: map[string]any{"value": "x"}, wantOK: true},
		{name: "struct", in: named{Value: "x"}, want: map[string]any{"value": "x"}, wantOK: true},
		{name: "pointer to struct", in: &named{Value: "x"}, want: map[string]any{"value": "x"}, wantOK: true},
		{
			name: "struct with integers at the limits of their types",
			in:   counts{Small: 7, Big: math.MaxInt64, Least: math.MinInt64, Huge: math.MaxUint64, Ratio: 1.5},
			want: map[string]any{
				"small": json.Number("7"),
				"big":   json.Number("9223372036854775807"),
				"least": json.Number("-9223372036854775808"),
				"huge":  json.Number("18446744073709551615"),
				"ratio": json.Number("1.5"),
			},
			wantOK: true,
		},
		{name: "map with an integer beyond float64 precision", in: map[string]int64{"n": beyondFloat64}, want: map[string]any{"n": json.Number("9007199254740993")}, wantOK: true},
		{name: "typed nil map", in: nilMap, wantOK: true},
		{name: "typed nil pointer", in: nilPointer, wantOK: true},
		{name: "string", in: "x"},
		{name: "number", in: 42},
		{name: "slice", in: []string{"x"}},
		{name: "value JSON cannot encode", in: make(chan int)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, ok := whatIfInputs(tt.in)
			assert.Equal(t, tt.wantOK, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

// A WhatIf input that is not a map[string]any reaches the plugin as the JSON
// object it encodes to, instead of being dropped in favor of the generic text.
func TestParityFix_WhatIfInputThatIsNotAMap(t *testing.T) {
	t.Parallel()

	type named struct {
		Value string `json:"value"`
	}
	p := staticprovider.New()
	wrapped := newParityWrapper(t, p)
	ctx := context.Background()

	const (
		specific = "Would return static value: x"
		noValue  = "Would return static value"
		generic  = "Would execute static provider"
	)
	tests := []struct {
		name    string
		in      any
		builtIn string
		plugin  string
	}{
		// The built-in WhatIf reads a map[string]any, so for it every other type
		// is an input it cannot read. The plugin form gets the object the value
		// encodes to.
		{"typed map", map[string]string{"value": "x"}, generic, specific},
		{"struct", named{Value: "x"}, generic, specific},
		{"pointer to struct", &named{Value: "x"}, generic, specific},
		{"typed nil map", map[string]string(nil), generic, noValue},

		// A value with no object form is described generically in both forms.
		{"string", "x", generic, generic},
		{"number", 42, generic, generic},
		{"slice", []string{"x"}, generic, generic},

		// The wire cannot tell an untyped nil from a nil map, and the plugin
		// reads absent input as a nil map.
		{"untyped nil", nil, generic, noValue},

		// The input the engine passes, for reference.
		{"map[string]any", map[string]any{"value": "x"}, specific, specific},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.builtIn, parityWhatIf(ctx, p, tt.in), "built-in")
			assert.Equal(t, tt.plugin, parityWhatIf(ctx, wrapped, tt.in), "plugin")
		})
	}
}

// parityWhatIfService is a plugin service whose DescribeWhatIf records the
// request it receives.
type parityWhatIfService struct {
	proto.PluginServiceClient
	got chan *proto.DescribeWhatIfRequest
}

func (s *parityWhatIfService) DescribeWhatIf(_ context.Context, req *proto.DescribeWhatIfRequest, _ ...grpc.CallOption) (*proto.DescribeWhatIfResponse, error) {
	s.got <- req
	return &proto.DescribeWhatIfResponse{Description: "described"}, nil
}

// parityWhatIfPlugin sends DescribeWhatIf through the host's gRPC client onto a
// recording service and leaves every other call to the mock.
type parityWhatIfPlugin struct {
	*MockProviderPlugin
	wire *GRPCClient
}

func (p parityWhatIfPlugin) DescribeWhatIf(ctx context.Context, name string, input map[string]any) (string, error) {
	return p.wire.DescribeWhatIf(ctx, name, input)
}

// The host encodes a WhatIf input that is not a map[string]any without losing a
// digit of any integer, so a plugin that reads the request with its integers
// kept receives them as they were. The SDK's server does not read them that way
// (D1, D2), which is where a number changes.
func TestParityFix_WhatIfInputKeepsIntegerDigitsOnTheWire(t *testing.T) {
	t.Parallel()

	type counts struct {
		Big   int64 `json:"big"`
		Least int64 `json:"least"`
	}
	svc := &parityWhatIfService{got: make(chan *proto.DescribeWhatIfRequest, 1)}
	mock := &MockProviderPlugin{descriptors: map[string]*provider.Descriptor{
		"test": {Name: "test", APIVersion: "v1", Version: semver.MustParse("1.0.0")},
	}}
	plug := parityWhatIfPlugin{MockProviderPlugin: mock, wire: &GRPCClient{client: svc}}
	w, err := NewProviderWrapper(NewClientFromPlugin(plug, "test"), "test")
	require.NoError(t, err)

	text, err := w.Descriptor().WhatIf(context.Background(), counts{Big: math.MaxInt64, Least: math.MinInt64})
	require.NoError(t, err)

	assert.Equal(t, "described", text)
	req := parityReceive(t, svc.got, "the request")
	assert.Equal(t, `{"big":9223372036854775807,"least":-9223372036854775808}`, string(req.GetInput()))
}

// parityExtractionMock builds a wrapper over a mock plugin whose ExtractDependencies
// is extract, with the given wrapper options.
func parityExtractionMock(t *testing.T, extract func(ctx context.Context) ([]string, error), opts ...WrapperOption) *ProviderWrapper {
	t.Helper()

	mock := &MockProviderPlugin{
		descriptors: map[string]*provider.Descriptor{
			"test": {
				Name: "test", APIVersion: "v1", Version: semver.MustParse("1.0.0"),
				ExtractDependencies: func(map[string]any) []string { return nil },
			},
		},
		extractDepsFunc: func(ctx context.Context, _ string, _ map[string]any) ([]string, error) {
			return extract(ctx)
		},
	}
	w, err := NewProviderWrapper(NewClientFromPlugin(mock, "test"), "test", opts...)
	require.NoError(t, err)
	return w
}

// parityExtractAsync runs the provider's dependency extraction on its own
// goroutine and returns a channel that delivers the result.
func parityExtractAsync(w provider.Provider) <-chan []string {
	done := make(chan []string, 1)
	go func() { done <- w.Descriptor().ExtractDependencies(map[string]any{}) }()
	return done
}

// parityReceive returns the value sent on ch, failing the test if none arrives
// within parityWaitTimeout.
func parityReceive[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(parityWaitTimeout):
		require.FailNow(t, "timed out waiting for "+what)
		panic("unreachable")
	}
}

type parityExtractCtxKey struct{}

// The wrapper's dependency extraction runs under the context the wrapper was
// built with, so that context's values, cancellation and deadline reach the call.
// Descriptor.ExtractDependencies has no context parameter, so the wrapper's own
// context is the only one there is.
func TestParityFix_ExtractDependenciesHonorsTheWrapperContext(t *testing.T) {
	t.Parallel()

	t.Run("the call carries the values of the wrapper context", func(t *testing.T) {
		t.Parallel()

		seen := make(chan any, 1)
		parent := context.WithValue(context.Background(), parityExtractCtxKey{}, "from the caller")
		w := parityExtractionMock(t, func(ctx context.Context) ([]string, error) {
			seen <- ctx.Value(parityExtractCtxKey{})
			return []string{"dep"}, nil
		}, WithContext(parent))

		assert.Equal(t, []string{"dep"}, w.Descriptor().ExtractDependencies(map[string]any{}))
		assert.Equal(t, "from the caller", parityReceive(t, seen, "the plugin call"))
	})

	t.Run("cancelling the wrapper context ends a call in flight", func(t *testing.T) {
		t.Parallel()

		parent, cancel := context.WithCancel(context.Background())
		defer cancel()
		started, ended := make(chan struct{}), make(chan error, 1)
		w := parityExtractionMock(t, func(ctx context.Context) ([]string, error) {
			close(started)
			<-ctx.Done()
			ended <- ctx.Err()
			return nil, ctx.Err()
		}, WithContext(parent))

		done := parityExtractAsync(w)
		parityReceive(t, started, "the plugin call to start")
		cancel()

		assert.Nil(t, parityReceive(t, done, "extraction to end"))
		assert.ErrorIs(t, parityReceive(t, ended, "the plugin call to end"), context.Canceled)
	})

	t.Run("a deadline on the wrapper context shortens the call", func(t *testing.T) {
		t.Parallel()

		parent, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		ended := make(chan error, 1)
		w := parityExtractionMock(t, func(ctx context.Context) ([]string, error) {
			<-ctx.Done()
			ended <- ctx.Err()
			return nil, ctx.Err()
		}, WithContext(parent))

		assert.Nil(t, parityReceive(t, parityExtractAsync(w), "extraction to end"))
		assert.ErrorIs(t, parityReceive(t, ended, "the plugin call to end"), context.DeadlineExceeded)
	})

	t.Run("the extraction timeout bounds a call that nothing else bounds", func(t *testing.T) {
		t.Parallel()

		ended := make(chan error, 1)
		w := parityExtractionMock(t, func(ctx context.Context) ([]string, error) {
			<-ctx.Done()
			ended <- ctx.Err()
			return nil, ctx.Err()
		}, withExtractTimeout(50*time.Millisecond))

		assert.Nil(t, parityReceive(t, parityExtractAsync(w), "extraction to end"))
		assert.ErrorIs(t, parityReceive(t, ended, "the plugin call to end"), context.DeadlineExceeded)
	})

	t.Run("the extraction timeout wins over a later deadline on the wrapper context", func(t *testing.T) {
		t.Parallel()

		parent, cancel := context.WithTimeout(context.Background(), time.Hour)
		defer cancel()
		deadline := make(chan time.Time, 1)
		w := parityExtractionMock(t, func(ctx context.Context) ([]string, error) {
			d, _ := ctx.Deadline()
			deadline <- d
			return nil, nil
		}, WithContext(parent), withExtractTimeout(time.Minute))

		start := time.Now()
		w.Descriptor().ExtractDependencies(map[string]any{})
		got := parityReceive(t, deadline, "the plugin call")
		assert.WithinDuration(t, start.Add(time.Minute), got, 10*time.Second)
	})

	t.Run("a wrapper context that is already cancelled ends the call at once", func(t *testing.T) {
		t.Parallel()

		parent, cancel := context.WithCancel(context.Background())
		ended := make(chan error, 1)
		w := parityExtractionMock(t, func(ctx context.Context) ([]string, error) {
			<-ctx.Done()
			ended <- ctx.Err()
			return nil, ctx.Err()
		}, WithContext(parent))
		cancel()

		// Without this the call would wait for the extraction timeout.
		assert.Nil(t, parityReceive(t, parityExtractAsync(w), "extraction to end"))
		assert.ErrorIs(t, parityReceive(t, ended, "the plugin call to end"), context.Canceled)
	})

	t.Run("without a wrapper context the call still has the default bound", func(t *testing.T) {
		t.Parallel()

		deadline := make(chan time.Time, 1)
		w := parityExtractionMock(t, func(ctx context.Context) ([]string, error) {
			d, ok := ctx.Deadline()
			if !ok {
				return nil, errors.New("the call has no deadline")
			}
			deadline <- d
			return nil, nil
		})

		start := time.Now()
		w.Descriptor().ExtractDependencies(map[string]any{})
		got := parityReceive(t, deadline, "the plugin call")
		assert.WithinDuration(t, start.Add(defaultExtractDependenciesTimeout), got, 10*time.Second)
	})

	t.Run("a nil context is replaced by a background context", func(t *testing.T) {
		t.Parallel()

		//nolint:staticcheck // SA1012: a nil context is the case under test.
		w := parityExtractionMock(t, func(context.Context) ([]string, error) { return []string{"dep"}, nil }, WithContext(nil))
		assert.Equal(t, []string{"dep"}, w.Descriptor().ExtractDependencies(map[string]any{}))
	})
}

// A plugin pool registers its wrappers under the context that bounds the
// plugin's spawn, which ends as soon as the spawn does, long before the wrappers
// stop being used. Extraction through such a wrapper must not end with it.
func TestParityFix_ExtractDependenciesOutlivesTheSpawnContext(t *testing.T) {
	t.Parallel()

	t.Run("cancelling the spawn context during a call does not end the call", func(t *testing.T) {
		t.Parallel()

		spawn, cancel := context.WithCancel(context.Background())
		defer cancel()
		started, release := make(chan struct{}), make(chan struct{})
		w := parityExtractionMock(t, func(ctx context.Context) ([]string, error) {
			close(started)
			<-release
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return []string{"dep"}, nil
		}, WithSpawnContext(spawn))

		done := parityExtractAsync(w)
		parityReceive(t, started, "the plugin call to start")
		cancel()
		close(release)

		assert.Equal(t, []string{"dep"}, parityReceive(t, done, "extraction to end"))
	})

	t.Run("a call made after the spawn context ended runs", func(t *testing.T) {
		t.Parallel()

		cancelled, cancel := context.WithCancel(context.Background())
		cancel()
		expired, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
		defer stop()

		for name, spawn := range map[string]context.Context{"cancelled": cancelled, "past its deadline": expired} {
			w := parityExtractionMock(t, func(ctx context.Context) ([]string, error) {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				return []string{"dep"}, nil
			}, WithSpawnContext(spawn))

			assert.Equal(t, []string{"dep"}, w.Descriptor().ExtractDependencies(map[string]any{}), name)
		}
	})

	t.Run("the call carries the values of the spawn context after it ended", func(t *testing.T) {
		t.Parallel()

		seen := make(chan any, 1)
		spawn, cancel := context.WithCancel(context.WithValue(context.Background(), parityExtractCtxKey{}, "from the spawn"))
		w := parityExtractionMock(t, func(ctx context.Context) ([]string, error) {
			seen <- ctx.Value(parityExtractCtxKey{})
			return []string{"dep"}, nil
		}, WithSpawnContext(spawn))
		cancel()

		assert.Equal(t, []string{"dep"}, w.Descriptor().ExtractDependencies(map[string]any{}))
		assert.Equal(t, "from the spawn", parityReceive(t, seen, "the plugin call"))
	})

	t.Run("the extraction timeout still bounds the call", func(t *testing.T) {
		t.Parallel()

		spawn, cancel := context.WithCancel(context.Background())
		defer cancel()
		ended := make(chan error, 1)
		w := parityExtractionMock(t, func(ctx context.Context) ([]string, error) {
			<-ctx.Done()
			ended <- ctx.Err()
			return nil, ctx.Err()
		}, WithSpawnContext(spawn), withExtractTimeout(50*time.Millisecond))

		assert.Nil(t, parityReceive(t, parityExtractAsync(w), "extraction to end"))
		assert.ErrorIs(t, parityReceive(t, ended, "the plugin call to end"), context.DeadlineExceeded)
	})
}

// parityBlockingDescriptorPlugin is a plugin whose GetProviderDescriptor does
// not return until its context ends.
type parityBlockingDescriptorPlugin struct{ *MockProviderPlugin }

func (parityBlockingDescriptorPlugin) GetProviderDescriptor(ctx context.Context, _ string) (*provider.Descriptor, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// The spawn context bounds building the wrapper, so a plugin that does not
// answer GetProviderDescriptor ends the spawn at its timeout.
func TestParityFix_SpawnContextBoundsBuildingTheWrapper(t *testing.T) {
	t.Parallel()

	spawn, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	client := NewClientFromPlugin(parityBlockingDescriptorPlugin{&MockProviderPlugin{}}, "test")

	built := make(chan error, 1)
	go func() {
		_, err := NewProviderWrapper(client, "test", WithSpawnContext(spawn))
		built <- err
	}()

	assert.ErrorIs(t, parityReceive(t, built, "building the wrapper to end"), context.DeadlineExceeded)
}

func TestWrapperContextOptions(t *testing.T) {
	t.Parallel()

	first := context.WithValue(context.Background(), parityExtractCtxKey{}, "first")
	second := context.WithValue(context.Background(), parityExtractCtxKey{}, "second")
	var nilCtx context.Context

	tests := []struct {
		name       string
		opts       []WrapperOption
		wantCtx    context.Context
		wantDetach bool
	}{
		{name: "none", wantCtx: context.Background()},
		{name: "WithContext", opts: []WrapperOption{WithContext(first)}, wantCtx: first},
		{name: "WithSpawnContext", opts: []WrapperOption{WithSpawnContext(first)}, wantCtx: first, wantDetach: true},
		{name: "a later WithContext replaces WithSpawnContext", opts: []WrapperOption{WithSpawnContext(first), WithContext(second)}, wantCtx: second},
		{name: "a later WithSpawnContext replaces WithContext", opts: []WrapperOption{WithContext(first), WithSpawnContext(second)}, wantCtx: second, wantDetach: true},
		{name: "nil WithContext is ignored", opts: []WrapperOption{WithSpawnContext(first), WithContext(nilCtx)}, wantCtx: first, wantDetach: true},
		{name: "nil WithSpawnContext is ignored", opts: []WrapperOption{WithContext(first), WithSpawnContext(nilCtx)}, wantCtx: first},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := wrapperConfig{ctx: context.Background()}
			for _, o := range tt.opts {
				o(&cfg)
			}
			assert.Equal(t, tt.wantCtx, cfg.ctx)
			assert.Equal(t, tt.wantDetach, cfg.detachExtraction)
		})
	}
}
