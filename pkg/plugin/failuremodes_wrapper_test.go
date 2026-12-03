// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests call the real fixture through ProviderWrapper, which is what
// resolvers and actions call: the message a user reads, how many times the
// provider is named in it, and what output survives a failed call.

func newFixtureWrapper(t *testing.T, sb *plugintestutil.Sandbox) *ProviderWrapper {
	t.Helper()
	client := newFixtureClient(t, sb)
	wrapper, err := NewProviderWrapper(client, plugintestutil.ProviderName)
	require.NoError(t, err)
	return wrapper
}

func TestProviderWrapper_FailureMessagesNameThePluginAndProviderOnce(t *testing.T) {
	// Each wrapper context selects a different path through Execute.
	paths := map[string]func(context.Context) context.Context{
		"unary": func(ctx context.Context) context.Context { return ctx },
		"streaming to a terminal": func(ctx context.Context) context.Context {
			return provider.WithIOStreams(ctx, &provider.IOStreams{Out: io.Discard, ErrOut: io.Discard})
		},
		"streaming into a capture (action output as JSON)": func(ctx context.Context) context.Context {
			return provider.WithExecutionMode(ctx, provider.CapabilityAction)
		},
	}

	failures := map[string]struct {
		input map[string]any
		limit time.Duration
		// prefix is how the message must begin: the call error names the
		// provider itself, the others take the wrapper's "<provider>: ".
		prefix string
		exit   int
	}{
		"the plugin exits": {
			input:  map[string]any{"action": plugintestutil.ActionCrash},
			prefix: exitedMessage() + ": ",
			exit:   exitcode.GeneralError,
		},
		"the plugin never answers": {
			input:  map[string]any{"action": plugintestutil.ActionHang},
			limit:  hangLimit,
			prefix: "plugin " + fixturePlugin + " did not respond within ",
			exit:   exitcode.TimeoutError,
		},
		"the output cannot be decoded": {
			input:  map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedArray},
			prefix: plugintestutil.ProviderName + ": " + undecodableMessage() + ": ",
			exit:   exitcode.GeneralError,
		},
	}

	for pathName, withPath := range paths {
		for failName, f := range failures {
			t.Run(pathName+"/"+failName, func(t *testing.T) {
				sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
				wrapper := newFixtureWrapper(t, sb)
				limit := f.limit
				if limit == 0 {
					limit = defaultCallLimit
				}
				ctx, cancel := context.WithTimeout(withPath(context.Background()), limit)
				defer cancel()

				_, err := wrapper.Execute(ctx, f.input)

				require.Error(t, err)
				assert.True(t, strings.HasPrefix(err.Error(), f.prefix), "message %q should begin %q", err.Error(), f.prefix)
				assert.Equal(t, 1, strings.Count(err.Error(), plugintestutil.ProviderName+":"), "the provider is named once as a prefix")
				assert.Equal(t, f.exit, exitcode.GetCode(err))
			})
		}
	}
}

func TestProviderWrapper_PartialOutputStaysShownWhenTheCallFails(t *testing.T) {
	tests := map[string]struct {
		input   map[string]any
		limit   time.Duration
		wantErr string
		wantIs  error
	}{
		"the stream ends without a result": {
			input:   map[string]any{"action": plugintestutil.ActionPartialStream, "kind": plugintestutil.PartialNoResult},
			wantErr: plugintestutil.ProviderName + ": " + noResultMessage(),
			wantIs:  ErrStreamEndedWithoutResult,
		},
		"the plugin exits after a chunk": {
			input:   map[string]any{"action": plugintestutil.ActionPartialStream, "kind": plugintestutil.PartialCrash},
			wantErr: exitedMessage(),
			wantIs:  ErrPluginExited,
		},
		"the plugin stops answering after a chunk": {
			input:   map[string]any{"action": plugintestutil.ActionStreamHang},
			limit:   hangLimit,
			wantErr: "plugin " + fixturePlugin + " did not respond within",
			wantIs:  context.DeadlineExceeded,
		},
		"the plugin reports an error after a chunk": {
			input:   map[string]any{"action": plugintestutil.ActionStreamError, "message": "boom"},
			wantErr: plugintestutil.ProviderName + ": boom",
		},
		"the plugin aborts the stream after a chunk": {
			input:   map[string]any{"action": plugintestutil.ActionPartialStream, "kind": plugintestutil.PartialAbort},
			wantErr: "stream aborted",
		},
	}
	for name, tt := range tests {
		limit := tt.limit
		if limit == 0 {
			limit = defaultCallLimit
		}

		t.Run(name+"/shown on the terminal", func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			wrapper := newFixtureWrapper(t, sb)
			var stdout bytes.Buffer
			ctx, cancel := context.WithTimeout(provider.WithIOStreams(context.Background(), &provider.IOStreams{Out: &stdout, ErrOut: io.Discard}), limit)
			defer cancel()

			_, err := wrapper.Execute(ctx, tt.input)

			require.Error(t, err, "the call fails; it is not a silent success")
			assert.Contains(t, err.Error(), tt.wantErr)
			if tt.wantIs != nil {
				assert.ErrorIs(t, err, tt.wantIs)
			}
			assert.Equal(t, "partial\n", stdout.String(), "what was printed before the failure stays printed")
		})

		t.Run(name+"/kept for the action's result", func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			wrapper := newFixtureWrapper(t, sb)
			sink := &provider.CapturedStreamSink{}
			ctx := provider.WithCapturedStreamSink(provider.WithExecutionMode(context.Background(), provider.CapabilityAction), sink)
			ctx, cancel := context.WithTimeout(ctx, limit)
			defer cancel()

			_, err := wrapper.Execute(ctx, tt.input)

			require.Error(t, err)
			assert.Contains(t, err.Error(), tt.wantErr)
			assert.Equal(t, "partial\n", sink.Logs().Stdout, "the failed action's result carries what the plugin printed")
		})
	}
}

// A provider that has nothing to return still succeeds: it ends the stream with
// an empty result, which is what separates it from one that was cut off.
func TestProviderWrapper_EmptyResultIsStillASuccess(t *testing.T) {
	for _, kind := range []string{plugintestutil.MalformedEmpty, plugintestutil.MalformedNull} {
		t.Run(kind, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			wrapper := newFixtureWrapper(t, sb)
			var stdout bytes.Buffer
			terminal := provider.WithIOStreams(context.Background(), &provider.IOStreams{Out: &stdout, ErrOut: io.Discard})
			input := map[string]any{"action": plugintestutil.ActionMalformed, "kind": kind}

			for name, ctx := range map[string]context.Context{
				"unary":     context.Background(),
				"streaming": terminal,
			} {
				out, err := wrapper.Execute(ctx, input)
				require.NoError(t, err, name)
				require.NotNil(t, out, name)
			}
		})
	}
}
