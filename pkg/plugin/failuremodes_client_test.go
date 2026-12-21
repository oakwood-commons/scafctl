// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests drive a real plugin process through every way a call can go
// wrong and check what the host reports: a message that names the plugin and
// says what happened, the underlying error kept in the chain, the exit code the
// command would use, no hang past the caller's deadline, and nothing left behind
// once the client is released.

const (
	// The fixture binary is named after its package; the host derives the
	// plugin name from the file name.
	fixturePlugin = "lifecycleplugin"

	hangLimit = 300 * time.Millisecond

	// slack is how far past a caller's deadline a failed call may return before
	// the test calls it a hang.
	slack = 3 * time.Second
)

func exitedMessage() string {
	return "plugin " + fixturePlugin + " exited unexpectedly while running " + plugintestutil.ProviderName
}

func timeoutMessageRE() string {
	return `plugin ` + fixturePlugin + ` did not respond within [0-9.]+m?s while running ` + plugintestutil.ProviderName
}

func undecodableMessage() string {
	return "plugin " + fixturePlugin + " returned output that could not be decoded"
}

func noResultMessage() string {
	return "plugin " + fixturePlugin + " ended its output stream without a result"
}

func newFixtureClient(t *testing.T, sb *plugintestutil.Sandbox) *Client {
	t.Helper()
	client, err := NewClient(sb.Binary)
	require.NoError(t, err)
	t.Cleanup(client.Kill)
	return client
}

// outcome describes what a failed call must look like.
type outcome struct {
	contains   []string // substrings of the message
	matches    string   // regexp the message must match
	is         []error  // errors.Is must hold
	isNot      []error  // errors.Is must not hold
	exit       int      // exitcode.GetCode of the error
	chunksSeen int      // streaming: chunks delivered before the failure
}

func (o outcome) check(t *testing.T, err error, chunks int) {
	t.Helper()
	require.Error(t, err, "the call must fail, never succeed silently")
	for _, s := range o.contains {
		assert.Contains(t, err.Error(), s)
	}
	if o.matches != "" {
		assert.Regexp(t, o.matches, err.Error())
	}
	for _, target := range o.is {
		assert.ErrorIs(t, err, target)
	}
	for _, target := range o.isNot {
		assert.NotErrorIs(t, err, target)
	}
	assert.Equal(t, o.exit, exitcode.GetCode(err), "exit code of: %v", err)
	assert.Equal(t, o.chunksSeen, chunks, "chunks delivered before the failure")
}

func TestFailureModes_UnaryCall(t *testing.T) {
	crashed := outcome{
		contains: []string{exitedMessage(), "Unavailable"},
		is:       []error{ErrPluginExited},
		isNot:    []error{context.DeadlineExceeded, ErrMalformedOutput},
		exit:     exitcode.GeneralError,
	}
	malformed := outcome{
		contains: []string{undecodableMessage()},
		is:       []error{ErrMalformedOutput},
		isNot:    []error{ErrPluginExited, context.DeadlineExceeded},
		exit:     exitcode.GeneralError,
	}

	tests := map[string]struct {
		input map[string]any
		limit time.Duration
		want  outcome
	}{
		"the plugin exits in the middle of the call": {
			input: map[string]any{"action": plugintestutil.ActionCrash},
			want:  crashed,
		},
		"the plugin panics in the middle of the call": {
			input: map[string]any{"action": plugintestutil.ActionPanic},
			want:  crashed,
		},
		"the plugin never answers": {
			input: map[string]any{"action": plugintestutil.ActionHang},
			limit: hangLimit,
			want: outcome{
				matches:  timeoutMessageRE(),
				contains: []string{"DeadlineExceeded"},
				is:       []error{context.DeadlineExceeded},
				isNot:    []error{ErrPluginExited, ErrMalformedOutput},
				exit:     exitcode.TimeoutError,
			},
		},
		"the output is not JSON": {
			input: map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedInvalid},
			want:  malformed,
		},
		"the output is a JSON array": {
			input: map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedArray},
			want:  malformed,
		},
		"the output is cut off": {
			input: map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedTruncated},
			want:  malformed,
		},
		"the provider reports an error": {
			input: map[string]any{"action": plugintestutil.ActionError, "message": "boom", "exitCode": 5},
			want: outcome{
				contains: []string{"boom"},
				isNot:    []error{ErrPluginExited, ErrMalformedOutput, context.DeadlineExceeded},
				exit:     5,
			},
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			client := newFixtureClient(t, sb)
			limit := tt.limit
			if limit == 0 {
				limit = defaultCallLimit
			}
			ctx, cancel := context.WithTimeout(context.Background(), limit)
			defer cancel()

			start := time.Now()
			_, err := client.ExecuteProvider(ctx, plugintestutil.ProviderName, tt.input)
			elapsed := time.Since(start)

			tt.want.check(t, err, 0)
			assert.Less(t, elapsed, limit+slack, "the call returned by the caller's deadline instead of hanging")
			t.Logf("%v", err)

			client.Kill()
			sb.RequireClean(t, lifecycleTimeout)
		})
	}
}

// What-if and dependency extraction are calls to the plugin like any other: a
// plugin that exits or hangs in the middle of one is reported with the same
// message, sentinel and exit code as for a provider call, and a hung call
// returns at the caller's deadline.
func TestFailureModes_WhatIfAndDependencyCalls(t *testing.T) {
	calls := map[string]func(ctx context.Context, c *Client, input map[string]any) error{
		"what-if": func(ctx context.Context, c *Client, input map[string]any) error {
			_, err := c.DescribeWhatIf(ctx, plugintestutil.ProviderName, input)
			return err
		},
		"dependency extraction": func(ctx context.Context, c *Client, input map[string]any) error {
			_, err := c.ExtractDependencies(ctx, plugintestutil.ProviderName, input)
			return err
		},
	}

	crashed := outcome{
		contains: []string{exitedMessage(), "Unavailable"},
		is:       []error{ErrPluginExited},
		isNot:    []error{context.DeadlineExceeded, ErrMalformedOutput},
		exit:     exitcode.GeneralError,
	}
	tests := map[string]struct {
		input map[string]any
		limit time.Duration
		want  outcome
	}{
		"the plugin exits in the middle of the call": {
			input: map[string]any{"action": plugintestutil.ActionCrash},
			want:  crashed,
		},
		"the plugin panics in the middle of the call": {
			input: map[string]any{"action": plugintestutil.ActionPanic},
			want:  crashed,
		},
		"the plugin never answers": {
			input: map[string]any{"action": plugintestutil.ActionHang},
			limit: hangLimit,
			want: outcome{
				matches:  timeoutMessageRE(),
				contains: []string{"DeadlineExceeded"},
				is:       []error{context.DeadlineExceeded},
				isNot:    []error{ErrPluginExited, ErrMalformedOutput},
				exit:     exitcode.TimeoutError,
			},
		},
	}
	for callName, call := range calls {
		for name, tt := range tests {
			t.Run(callName+"/"+name, func(t *testing.T) {
				sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
				client := newFixtureClient(t, sb)
				limit := tt.limit
				if limit == 0 {
					limit = defaultCallLimit
				}
				ctx, cancel := context.WithTimeout(context.Background(), limit)
				defer cancel()

				start := time.Now()
				err := call(ctx, client, tt.input)
				elapsed := time.Since(start)

				tt.want.check(t, err, 0)
				assert.Less(t, elapsed, limit+slack, "the call returned by the caller's deadline instead of hanging")
				t.Logf("%v", err)

				client.Kill()
				sb.RequireClean(t, lifecycleTimeout)
			})
		}
	}
}

func TestFailureModes_EmptyAndNullOutputAreEmptySuccess(t *testing.T) {
	for _, kind := range []string{plugintestutil.MalformedEmpty, plugintestutil.MalformedNull} {
		t.Run(kind+" unary", func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			client := newFixtureClient(t, sb)

			out, err := client.ExecuteProvider(context.Background(), plugintestutil.ProviderName,
				map[string]any{"action": plugintestutil.ActionMalformed, "kind": kind})

			require.NoError(t, err)
			require.NotNil(t, out)
			assert.Nil(t, out.Data)
		})
		t.Run(kind+" streaming", func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			client := newFixtureClient(t, sb)

			var result *StreamChunk
			err := client.ExecuteProviderStream(context.Background(), plugintestutil.ProviderName,
				map[string]any{"action": plugintestutil.ActionMalformed, "kind": kind},
				func(c StreamChunk) {
					if c.Result != nil {
						result = &c
					}
				})

			require.NoError(t, err)
			require.NotNil(t, result, "the stream delivered a result")
			assert.Nil(t, result.Result.Data)
		})
	}
}

func TestFailureModes_StreamingCall(t *testing.T) {
	crashed := outcome{
		contains: []string{exitedMessage(), "stream receive error"},
		is:       []error{ErrPluginExited},
		isNot:    []error{ErrStreamEndedWithoutResult, context.DeadlineExceeded},
		exit:     exitcode.GeneralError,
	}
	malformed := outcome{
		contains: []string{undecodableMessage()},
		is:       []error{ErrMalformedOutput},
		isNot:    []error{ErrStreamEndedWithoutResult, ErrPluginExited},
		exit:     exitcode.GeneralError,
	}

	tests := map[string]struct {
		input map[string]any
		limit time.Duration
		want  outcome
	}{
		"the plugin exits before sending anything": {
			input: map[string]any{"action": plugintestutil.ActionCrash},
			want:  crashed,
		},
		"the plugin exits after sending a chunk": {
			input: map[string]any{"action": plugintestutil.ActionPartialStream, "kind": plugintestutil.PartialCrash},
			want: outcome{
				contains:   crashed.contains,
				is:         crashed.is,
				isNot:      crashed.isNot,
				exit:       crashed.exit,
				chunksSeen: 1,
			},
		},
		"the plugin never answers": {
			input: map[string]any{"action": plugintestutil.ActionHang},
			limit: hangLimit,
			want: outcome{
				matches: timeoutMessageRE(),
				is:      []error{context.DeadlineExceeded},
				isNot:   []error{ErrPluginExited, ErrStreamEndedWithoutResult},
				exit:    exitcode.TimeoutError,
			},
		},
		"the plugin stops answering after sending a chunk": {
			input: map[string]any{"action": plugintestutil.ActionStreamHang},
			limit: hangLimit,
			want: outcome{
				matches:    timeoutMessageRE(),
				is:         []error{context.DeadlineExceeded},
				isNot:      []error{ErrPluginExited, ErrStreamEndedWithoutResult},
				exit:       exitcode.TimeoutError,
				chunksSeen: 1,
			},
		},
		"the stream ends without a result": {
			input: map[string]any{"action": plugintestutil.ActionPartialStream, "kind": plugintestutil.PartialNoResult},
			want: outcome{
				contains:   []string{noResultMessage()},
				is:         []error{ErrStreamEndedWithoutResult},
				isNot:      []error{ErrPluginExited, context.DeadlineExceeded, ErrMalformedOutput},
				exit:       exitcode.GeneralError,
				chunksSeen: 1,
			},
		},
		"the stream is aborted by the plugin": {
			input: map[string]any{"action": plugintestutil.ActionPartialStream, "kind": plugintestutil.PartialAbort},
			want: outcome{
				contains:   []string{"fixture: stream aborted"},
				isNot:      []error{ErrStreamEndedWithoutResult, ErrPluginExited, context.DeadlineExceeded},
				exit:       exitcode.GeneralError,
				chunksSeen: 1,
			},
		},
		"the stream carries an error result after a chunk": {
			input: map[string]any{"action": plugintestutil.ActionStreamError, "message": "boom", "exitCode": 7},
			want: outcome{
				contains: []string{"boom"},
				isNot:    []error{ErrStreamEndedWithoutResult, ErrPluginExited, context.DeadlineExceeded},
				exit:     7,
				// The chunk, and the error that follows it.
				chunksSeen: 2,
			},
		},
		"the output is not JSON": {
			input: map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedInvalid},
			want:  malformed,
		},
		"the output is a JSON array": {
			input: map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedArray},
			want:  malformed,
		},
		"the output is cut off": {
			input: map[string]any{"action": plugintestutil.ActionMalformed, "kind": plugintestutil.MalformedTruncated},
			want:  malformed,
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
			client := newFixtureClient(t, sb)
			limit := tt.limit
			if limit == 0 {
				limit = defaultCallLimit
			}
			ctx, cancel := context.WithTimeout(context.Background(), limit)
			defer cancel()

			chunks := 0
			start := time.Now()
			err := client.ExecuteProviderStream(ctx, plugintestutil.ProviderName, tt.input, func(StreamChunk) { chunks++ })
			elapsed := time.Since(start)

			tt.want.check(t, err, chunks)
			assert.Less(t, elapsed, limit+slack, "the call returned by the caller's deadline instead of hanging")
			t.Logf("%v", err)

			client.Kill()
			sb.RequireClean(t, lifecycleTimeout)
		})
	}
}

// A stream that does end properly is not affected: chunks, then a result.
func TestFailureModes_StreamThatEndsWithAResultSucceeds(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
	client := newFixtureClient(t, sb)

	var chunks []StreamChunk
	err := client.ExecuteProviderStream(context.Background(), plugintestutil.ProviderName,
		map[string]any{"action": plugintestutil.ActionStream}, func(c StreamChunk) { chunks = append(chunks, c) })

	require.NoError(t, err)
	require.Len(t, chunks, 4)
	require.NotNil(t, chunks[3].Result)
}

// A cancelled call is the caller's doing, not a plugin failure: it is not
// reported as the plugin exiting or timing out, and it keeps the interrupt exit
// code.
func TestFailureModes_CancelledCallIsNotAPluginFailure(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
	client := newFixtureClient(t, sb)

	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(hangLimit, cancel)
	_, err := client.ExecuteProvider(ctx, plugintestutil.ProviderName, map[string]any{"action": plugintestutil.ActionHang})

	require.Error(t, err)
	assert.NotErrorIs(t, err, ErrPluginExited)
	assert.NotErrorIs(t, err, context.DeadlineExceeded)
	assert.NotContains(t, err.Error(), "did not respond")
	assert.Equal(t, exitcode.Interrupted, exitcode.GetCode(errors.Join(context.Canceled, err)))
}

// A call that is queued behind another call on the same client, waiting for its
// turn, reports a deadline the same way a call that reached the plugin does.
func TestFailureModes_CallQueuedBehindAHungCallTimesOutWithTheSameMessage(t *testing.T) {
	sb := plugintestutil.NewSandbox(t, plugintestutil.Config{})
	client := newFixtureClient(t, sb)

	// Two independent runs (separate redaction trackers) take turns on one
	// plugin. The first wedges it; the second never gets to speak.
	first := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err := client.ExecuteProvider(ctx, plugintestutil.ProviderName, map[string]any{"action": plugintestutil.ActionHang})
		first <- err
	}()
	require.Eventually(t, func() bool { return len(sb.CallNames(sb.LivePIDs()[0])) > 0 }, lifecycleTimeout, 10*time.Millisecond,
		"the first call reached the plugin")

	ctx, cancel := context.WithTimeout(context.Background(), hangLimit)
	defer cancel()
	_, err := client.ExecuteProvider(ctx, plugintestutil.ProviderName, nil)

	require.Error(t, err)
	assert.Regexp(t, timeoutMessageRE(), err.Error())
	assert.ErrorIs(t, err, context.DeadlineExceeded)
	assert.Equal(t, exitcode.TimeoutError, exitcode.GetCode(err))
	require.Error(t, <-first)
}
