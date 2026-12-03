// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package providerplugin

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Masterminds/semver/v3"
	sdkplugin "github.com/oakwood-commons/scafctl-plugin-sdk/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// stub is a provider whose behavior each test sets directly.
type stub struct {
	desc    provider.Descriptor
	execute func(ctx context.Context, input any) (*provider.Output, error)
}

func (s *stub) Descriptor() *provider.Descriptor { return &s.desc }

func (s *stub) Execute(ctx context.Context, input any) (*provider.Output, error) {
	return s.execute(ctx, input)
}

func newStub(name string, execute func(ctx context.Context, input any) (*provider.Output, error)) *stub {
	return &stub{
		desc: provider.Descriptor{
			Name:       name,
			APIVersion: "v1",
			Version:    semver.MustParse("1.0.0"),
		},
		execute: execute,
	}
}

func echo(_ context.Context, input any) (*provider.Output, error) {
	return &provider.Output{Data: input}, nil
}

func TestAdapter_GetProviders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		providers []provider.Provider
		want      []string
	}{
		{name: "none", want: nil},
		{
			name:      "sorted by name",
			providers: []provider.Provider{newStub("zeta", echo), newStub("alpha", echo)},
			want:      []string{"alpha", "zeta"},
		},
		{
			name:      "duplicate name listed once",
			providers: []provider.Provider{newStub("alpha", echo), newStub("alpha", echo)},
			want:      []string{"alpha"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := New(tt.providers...).GetProviders(context.Background())
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestAdapter_GetProviders_ReturnsCopy(t *testing.T) {
	t.Parallel()

	a := New(newStub("alpha", echo))
	first, err := a.GetProviders(context.Background())
	require.NoError(t, err)
	first[0] = "mutated"

	second, err := a.GetProviders(context.Background())
	require.NoError(t, err)
	assert.Equal(t, []string{"alpha"}, second)
}

func TestAdapter_Lookup(t *testing.T) {
	t.Parallel()

	withDecode := newStub("typed", echo)
	withDecode.desc.Decode = func(m map[string]any) (any, error) { return m, nil }
	a := New(newStub("plain", echo), withDecode)
	ctx := context.Background()

	t.Run("descriptor of served provider", func(t *testing.T) {
		t.Parallel()
		d, err := a.GetProviderDescriptor(ctx, "plain")
		require.NoError(t, err)
		assert.Equal(t, "plain", d.Name)
	})

	// Every method that names a provider refuses an unknown or undecodable one.
	for _, name := range []string{"missing", "typed"} {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			_, err := a.GetProviderDescriptor(ctx, name)
			require.Error(t, err)
			_, err = a.ExecuteProvider(ctx, name, map[string]any{})
			require.Error(t, err)
			err = a.ExecuteProviderStream(ctx, name, map[string]any{}, func(sdkplugin.StreamChunk) {})
			require.Error(t, err)
			_, err = a.DescribeWhatIf(ctx, name, map[string]any{})
			require.Error(t, err)
			_, err = a.ExtractDependencies(ctx, name, map[string]any{})
			require.Error(t, err)
		})
	}

	t.Run("decode refusal names the cause", func(t *testing.T) {
		t.Parallel()
		_, err := a.ExecuteProvider(ctx, "typed", map[string]any{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "Descriptor.Decode")
	})
}

func TestAdapter_ExecuteProvider(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	a := New(
		newStub("ok", echo),
		newStub("fail", func(context.Context, any) (*provider.Output, error) { return nil, boom }),
	)

	t.Run("forwards input and output", func(t *testing.T) {
		t.Parallel()
		in := map[string]any{"k": "v"}
		out, err := a.ExecuteProvider(context.Background(), "ok", in)
		require.NoError(t, err)
		assert.Equal(t, in, out.Data)
	})

	t.Run("returns the provider error unchanged", func(t *testing.T) {
		t.Parallel()
		_, err := a.ExecuteProvider(context.Background(), "fail", nil)
		assert.ErrorIs(t, err, boom)
	})

	t.Run("gives the provider no IOStreams", func(t *testing.T) {
		t.Parallel()
		var seen bool
		probe := newStub("probe", func(ctx context.Context, _ any) (*provider.Output, error) {
			_, seen = provider.IOStreamsFromContext(ctx)
			return &provider.Output{}, nil
		})
		_, err := New(probe).ExecuteProvider(context.Background(), "probe", nil)
		require.NoError(t, err)
		assert.False(t, seen)
	})
}

func TestAdapter_ExecuteProviderStream(t *testing.T) {
	t.Parallel()

	boom := errors.New("boom")
	chatty := newStub("chatty", func(ctx context.Context, _ any) (*provider.Output, error) {
		streams, ok := provider.IOStreamsFromContext(ctx)
		if !ok {
			return nil, errors.New("no IOStreams in context")
		}
		_, _ = fmt.Fprint(streams.Out, "out-1")
		_, _ = fmt.Fprint(streams.ErrOut, "err-1")
		_, _ = fmt.Fprint(streams.Out, "out-2")
		_, _ = streams.Out.Write(nil)
		return &provider.Output{Data: "done", Streamed: true}, nil
	})
	silent := newStub("silent", echo)
	empty := newStub("empty", func(context.Context, any) (*provider.Output, error) { return nil, nil })
	broken := newStub("broken", func(ctx context.Context, _ any) (*provider.Output, error) {
		streams, _ := provider.IOStreamsFromContext(ctx)
		_, _ = fmt.Fprint(streams.Out, "partial")
		return nil, boom
	})
	a := New(chatty, silent, empty, broken)

	collect := func(name string) ([]sdkplugin.StreamChunk, error) {
		var chunks []sdkplugin.StreamChunk
		err := a.ExecuteProviderStream(context.Background(), name, map[string]any{"k": "v"}, func(c sdkplugin.StreamChunk) {
			chunks = append(chunks, c)
		})
		return chunks, err
	}

	t.Run("relays each write then the result", func(t *testing.T) {
		t.Parallel()
		chunks, err := collect("chatty")
		require.NoError(t, err)
		require.Len(t, chunks, 4)
		assert.Equal(t, []byte("out-1"), chunks[0].Stdout)
		assert.Equal(t, []byte("err-1"), chunks[1].Stderr)
		assert.Equal(t, []byte("out-2"), chunks[2].Stdout)
		require.NotNil(t, chunks[3].Result)
		assert.Equal(t, "done", chunks[3].Result.Data)
		assert.True(t, chunks[3].Result.Streamed)
	})

	t.Run("provider that writes nothing sends only the result", func(t *testing.T) {
		t.Parallel()
		chunks, err := collect("silent")
		require.NoError(t, err)
		require.Len(t, chunks, 1)
		require.NotNil(t, chunks[0].Result)
		assert.Equal(t, map[string]any{"k": "v"}, chunks[0].Result.Data)
	})

	t.Run("nil result sends no result chunk", func(t *testing.T) {
		t.Parallel()
		chunks, err := collect("empty")
		require.NoError(t, err)
		assert.Empty(t, chunks)
	})

	t.Run("error is returned after the writes that preceded it", func(t *testing.T) {
		t.Parallel()
		chunks, err := collect("broken")
		require.ErrorIs(t, err, boom)
		require.Len(t, chunks, 1)
		assert.Equal(t, []byte("partial"), chunks[0].Stdout)
	})

	t.Run("chunk does not alias the written buffer", func(t *testing.T) {
		t.Parallel()
		buf := []byte("abc")
		reuse := newStub("reuse", func(ctx context.Context, _ any) (*provider.Output, error) {
			streams, _ := provider.IOStreamsFromContext(ctx)
			_, _ = streams.Out.Write(buf)
			copy(buf, "xyz")
			return nil, nil
		})
		var got []sdkplugin.StreamChunk
		err := New(reuse).ExecuteProviderStream(context.Background(), "reuse", nil, func(c sdkplugin.StreamChunk) {
			got = append(got, c)
		})
		require.NoError(t, err)
		require.Len(t, got, 1)
		assert.Equal(t, []byte("abc"), got[0].Stdout)
	})
}

func TestAdapter_DescribeWhatIf(t *testing.T) {
	t.Parallel()

	// The text names the type and content of the input the provider received.
	withWhatIf := newStub("with", echo)
	withWhatIf.desc.WhatIf = func(_ context.Context, input any) (string, error) {
		return fmt.Sprintf("%T %v", input, input), nil
	}
	failing := newStub("failing", echo)
	failing.desc.WhatIf = func(context.Context, any) (string, error) { return "", errors.New("whatif failed") }
	a := New(withWhatIf, failing, newStub("without", echo))
	ctx := context.Background()

	t.Run("provider without WhatIf describes nothing", func(t *testing.T) {
		t.Parallel()
		got, err := a.DescribeWhatIf(ctx, "without", map[string]any{})
		require.NoError(t, err)
		assert.Empty(t, got)
	})

	t.Run("map input is passed as a map", func(t *testing.T) {
		t.Parallel()
		got, err := a.DescribeWhatIf(ctx, "with", map[string]any{"k": "v"})
		require.NoError(t, err)
		assert.Equal(t, "map[string]interface {} map[k:v]", got)
	})

	t.Run("nil map input is passed as a nil map, not as an absent input", func(t *testing.T) {
		t.Parallel()
		got, err := a.DescribeWhatIf(ctx, "with", nil)
		require.NoError(t, err)
		assert.Equal(t, "map[string]interface {} map[]", got)
	})

	t.Run("WhatIf error is returned", func(t *testing.T) {
		t.Parallel()
		_, err := a.DescribeWhatIf(ctx, "failing", map[string]any{})
		require.Error(t, err)
	})
}

func TestAdapter_ExtractDependencies(t *testing.T) {
	t.Parallel()

	with := newStub("with", echo)
	with.desc.ExtractDependencies = func(in map[string]any) []string {
		return []string{fmt.Sprint(in["dep"])}
	}
	a := New(with, newStub("without", echo))
	ctx := context.Background()

	got, err := a.ExtractDependencies(ctx, "with", map[string]any{"dep": "x"})
	require.NoError(t, err)
	assert.Equal(t, []string{"x"}, got)

	got, err = a.ExtractDependencies(ctx, "without", map[string]any{"dep": "x"})
	require.NoError(t, err)
	assert.Nil(t, got)
}

func TestAdapter_ConfigureAndStopAreNoOps(t *testing.T) {
	t.Parallel()

	a := New(newStub("alpha", echo))
	require.NoError(t, a.ConfigureProvider(context.Background(), "alpha", sdkplugin.ProviderConfig{Quiet: true}))
	require.NoError(t, a.StopProvider(context.Background(), "alpha"))
}
