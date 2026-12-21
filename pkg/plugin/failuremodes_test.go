// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Masterminds/semver/v3"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin/identity"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/redact"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestClassifyCallFailure(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		err  error
		want callFailureKind
	}{
		"nil":                          {err: nil, want: callFailureNone},
		"application error":            {err: errors.New("boom"), want: callFailureNone},
		"gRPC unavailable":             {err: status.Error(codes.Unavailable, "gone"), want: callFailureExited},
		"wrapped gRPC unavailable":     {err: fmt.Errorf("stream receive error: %w", status.Error(codes.Unavailable, "gone")), want: callFailureExited},
		"gRPC deadline":                {err: status.Error(codes.DeadlineExceeded, "slow"), want: callFailureTimeout},
		"wrapped gRPC deadline":        {err: fmt.Errorf("call: %w", status.Error(codes.DeadlineExceeded, "slow")), want: callFailureTimeout},
		"context deadline":             {err: context.DeadlineExceeded, want: callFailureTimeout},
		"gRPC cancelled":               {err: status.Error(codes.Canceled, "stop"), want: callFailureNone},
		"context cancelled":            {err: context.Canceled, want: callFailureNone},
		"cancelled outranks a timeout": {err: errors.Join(context.Canceled, context.DeadlineExceeded), want: callFailureNone},
		"gRPC internal":                {err: status.Error(codes.Internal, "oops"), want: callFailureNone},
		"gRPC unimplemented":           {err: status.Error(codes.Unimplemented, "old plugin"), want: callFailureNone},
		"gRPC invalid argument":        {err: status.Error(codes.InvalidArgument, "bad"), want: callFailureNone},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, classifyCallFailure(tt.err))
		})
	}
}

func TestRoundBudget(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		remaining time.Duration
		want      time.Duration
	}{
		"nothing left":              {remaining: 0, want: 0},
		"already past":              {remaining: -time.Second, want: 0},
		"a few milliseconds":        {remaining: 5 * time.Millisecond, want: 0},
		"just under thirty seconds": {remaining: 29*time.Second + 998*time.Millisecond, want: 30 * time.Second},
		"just under five minutes":   {remaining: 4*time.Minute + 59*time.Second + 990*time.Millisecond, want: 5 * time.Minute},
		"a little under 300ms":      {remaining: 299 * time.Millisecond, want: 300 * time.Millisecond},
		"just over a second":        {remaining: time.Second + 20*time.Millisecond, want: time.Second},
		"a budget already eroded":   {remaining: 29*time.Second + 700*time.Millisecond, want: 29*time.Second + 700*time.Millisecond},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, roundBudget(tt.remaining))
		})
	}
}

func TestCallBudget(t *testing.T) {
	t.Parallel()

	expired, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	t.Cleanup(cancel)
	far, cancelFar := context.WithTimeout(context.Background(), time.Hour)
	t.Cleanup(cancelFar)

	assert.Zero(t, callBudget(context.Background()), "no deadline")
	assert.Zero(t, callBudget(expired), "deadline passed")

	// The budget reads the deadline: a distant one is almost all of its hour,
	// whatever the clock does in between.
	budget := callBudget(far)
	assert.Greater(t, budget, 59*time.Minute)
	assert.LessOrEqual(t, budget, time.Hour)
}

// durationWithin returns the duration a timeout message reports.
func durationWithin(t *testing.T, message string) time.Duration {
	t.Helper()
	m := regexp.MustCompile(`did not respond within ([0-9hms.]+) while running`).FindStringSubmatch(message)
	require.Len(t, m, 2, "no limit in %q", message)
	d, err := time.ParseDuration(m[1])
	require.NoError(t, err)
	return d
}

func TestPluginCallError(t *testing.T) {
	t.Parallel()

	cause := status.Error(codes.DeadlineExceeded, "context deadline exceeded")

	t.Run("timeout with a limit", func(t *testing.T) {
		t.Parallel()
		err := wrapCallFailure("exec", "shell", 30*time.Second, cause)
		assert.Equal(t, "plugin exec did not respond within 30s while running shell: "+cause.Error(), err.Error())
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.NotErrorIs(t, err, ErrPluginExited)
		assert.ErrorIs(t, err, cause, "the gRPC error stays in the chain")
		assert.Equal(t, codes.DeadlineExceeded, status.Code(err))
		var timeout interface{ Timeout() bool }
		require.ErrorAs(t, err, &timeout)
		assert.True(t, timeout.Timeout())
		assert.Equal(t, exitcode.TimeoutError, exitcode.GetCode(err))
	})

	t.Run("timeout without a limit", func(t *testing.T) {
		t.Parallel()
		err := wrapCallFailure("exec", "shell", 0, cause)
		assert.Equal(t, "plugin exec did not respond before the deadline while running shell: "+cause.Error(), err.Error())
	})

	t.Run("process exited", func(t *testing.T) {
		t.Parallel()
		gone := status.Error(codes.Unavailable, "error reading from server: EOF")
		err := wrapCallFailure("exec", "shell", 30*time.Second, gone)
		assert.Equal(t, "plugin exec exited unexpectedly while running shell: "+gone.Error(), err.Error())
		assert.ErrorIs(t, err, ErrPluginExited)
		assert.NotErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
		var timeout interface{ Timeout() bool }
		require.ErrorAs(t, err, &timeout)
		assert.False(t, timeout.Timeout())
	})

	t.Run("an error that does not show the process gone is returned unchanged", func(t *testing.T) {
		t.Parallel()
		plain := errors.New("boom")
		assert.Same(t, plain, wrapCallFailure("exec", "shell", 0, plain))
		assert.NoError(t, wrapCallFailure("exec", "shell", 0, nil))
	})

	t.Run("an error already wrapped is not wrapped again", func(t *testing.T) {
		t.Parallel()
		once := wrapCallFailure("exec", "shell", time.Second, cause)
		assert.Same(t, once, wrapCallFailure("exec", "shell", time.Second, once))
		outer := fmt.Errorf("stream: %w", once)
		assert.Equal(t, outer, wrapCallFailure("exec", "shell", time.Second, outer))
	})

	t.Run("an unknown plugin name falls back to the provider", func(t *testing.T) {
		t.Parallel()
		err := wrapCallFailure("", "shell", time.Second, status.Error(codes.Unavailable, "gone"))
		assert.Contains(t, err.Error(), "plugin shell exited unexpectedly while running shell")
	})

	t.Run("a kindless error reads as its cause", func(t *testing.T) {
		t.Parallel()
		e := &pluginCallError{err: errors.New("boom")}
		assert.Equal(t, "boom", e.Error())
		assert.False(t, e.Is(ErrPluginExited))
		assert.False(t, e.Is(context.DeadlineExceeded))
		assert.False(t, e.Is(errors.New("other")))
	})
}

func TestMalformedAndStreamEndedErrors(t *testing.T) {
	t.Parallel()

	inner := errors.New("invalid character 'h'")
	err := malformedOutputError("exec", inner)
	assert.Equal(t, "plugin exec returned output that could not be decoded: invalid character 'h'", err.Error())
	assert.ErrorIs(t, err, ErrMalformedOutput)
	assert.ErrorIs(t, err, inner)
	assert.NotErrorIs(t, err, ErrPluginExited)

	ended := streamEndedWithoutResultError("exec")
	assert.Equal(t, "plugin exec ended its output stream without a result", ended.Error())
	assert.ErrorIs(t, ended, ErrStreamEndedWithoutResult)
}

func TestWrapProviderError_NamesTheProviderOnce(t *testing.T) {
	t.Parallel()

	gone := wrapCallFailure("exec", "shell", time.Second, status.Error(codes.Unavailable, "gone"))
	timedOut := wrapCallFailure("exec", "shell", time.Second, status.Error(codes.DeadlineExceeded, "slow"))

	tests := map[string]struct {
		name string
		err  error
		want string
	}{
		"nil":                                          {name: "shell", err: nil, want: ""},
		"a plain error is prefixed":                    {name: "shell", err: errors.New("boom"), want: "shell: boom"},
		"an empty name adds nothing":                   {name: "", err: errors.New("boom"), want: "boom"},
		"an error already prefixed":                    {name: "shell", err: errors.New("shell: boom"), want: "shell: boom"},
		"a process exit names it":                      {name: "shell", err: gone, want: gone.Error()},
		"a timeout names it":                           {name: "shell", err: timedOut, want: timedOut.Error()},
		"an error naming another provider is prefixed": {name: "other", err: gone, want: "other: " + gone.Error()},
		"an undecodable output is not":                 {name: "shell", err: malformedOutputError("exec", errors.New("eof")), want: "shell: plugin exec returned output that could not be decoded: eof"},
		"a missing result is not":                      {name: "shell", err: streamEndedWithoutResultError("exec"), want: "shell: plugin exec ended its output stream without a result"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := wrapProviderError(tt.name, tt.err)
			if tt.err == nil {
				assert.NoError(t, got)
				return
			}
			assert.Equal(t, tt.want, got.Error())
		})
	}

	t.Run("the cause stays reachable", func(t *testing.T) {
		t.Parallel()
		assert.ErrorIs(t, wrapProviderError("shell", gone), ErrPluginExited)
		assert.ErrorIs(t, wrapProviderError("shell", streamEndedWithoutResultError("exec")), ErrStreamEndedWithoutResult)
	})
}

// --- GRPCClient, against an in-process stand-in for the plugin ---

func streamOf(chunks ...*proto.ExecuteProviderStreamChunk) func(context.Context, *proto.ExecuteProviderRequest) (proto.PluginService_ExecuteProviderStreamClient, error) {
	return func(context.Context, *proto.ExecuteProviderRequest) (proto.PluginService_ExecuteProviderStreamClient, error) {
		return &mockStreamClient{chunks: chunks}, nil
	}
}

func stdoutChunk(s string) *proto.ExecuteProviderStreamChunk {
	return &proto.ExecuteProviderStreamChunk{Chunk: &proto.ExecuteProviderStreamChunk_Stdout{Stdout: []byte(s)}}
}

func stderrChunk(s string) *proto.ExecuteProviderStreamChunk {
	return &proto.ExecuteProviderStreamChunk{Chunk: &proto.ExecuteProviderStreamChunk_Stderr{Stderr: []byte(s)}}
}

func resultChunk(output, errText string) *proto.ExecuteProviderStreamChunk {
	return &proto.ExecuteProviderStreamChunk{Chunk: &proto.ExecuteProviderStreamChunk_Result{
		Result: &proto.ExecuteProviderResponse{Output: []byte(output), Error: errText},
	}}
}

func TestGRPCClient_ExecuteProviderStream_EndWithoutResult(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		chunks      []*proto.ExecuteProviderStreamChunk
		wantErr     error
		wantStdout  string
		wantResults int
		wantErrText string
	}{
		"no chunk at all": {
			chunks:  nil,
			wantErr: ErrStreamEndedWithoutResult,
		},
		"output chunks and no result": {
			chunks:     []*proto.ExecuteProviderStreamChunk{stdoutChunk("one\n"), stderrChunk("note\n"), stdoutChunk("two\n")},
			wantErr:    ErrStreamEndedWithoutResult,
			wantStdout: "one\ntwo\n",
		},
		"an empty result is a success": {
			chunks:      []*proto.ExecuteProviderStreamChunk{stdoutChunk("one\n"), resultChunk("{}", "")},
			wantStdout:  "one\n",
			wantResults: 1,
		},
		"a null result is a success": {
			chunks:      []*proto.ExecuteProviderStreamChunk{resultChunk("null", "")},
			wantResults: 1,
		},
		"a result with no bytes is a success": {
			chunks:      []*proto.ExecuteProviderStreamChunk{resultChunk("", "")},
			wantResults: 1,
		},
		"an error result wins over the missing-result rule": {
			chunks:      []*proto.ExecuteProviderStreamChunk{stdoutChunk("one\n"), resultChunk("", "boom")},
			wantStdout:  "one\n",
			wantErrText: "boom",
		},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := &GRPCClient{
				client:     &mockPluginServiceClient{executeProviderStreamFunc: streamOf(tt.chunks...)},
				pluginName: "exec",
			}

			var stdout string
			var results int
			var errText string
			err := client.ExecuteProviderStream(context.Background(), "shell", nil, func(c StreamChunk) {
				stdout += string(c.Stdout)
				if c.Result != nil {
					results++
				}
				if c.Error != "" {
					errText = c.Error
				}
			})

			switch {
			case tt.wantErr != nil:
				require.ErrorIs(t, err, tt.wantErr)
				assert.Equal(t, "plugin exec ended its output stream without a result", err.Error())
			case tt.wantErrText != "":
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.wantErrText)
				assert.NotErrorIs(t, err, ErrStreamEndedWithoutResult)
				assert.Equal(t, tt.wantErrText, errText)
			default:
				require.NoError(t, err)
			}
			assert.Equal(t, tt.wantStdout, stdout, "chunks already forwarded stay forwarded")
			assert.Equal(t, tt.wantResults, results)
		})
	}
}

func TestGRPCClient_FailureMessages(t *testing.T) {
	t.Parallel()

	gone := status.Error(codes.Unavailable, "error reading from server: EOF")
	slow := status.Error(codes.DeadlineExceeded, "context deadline exceeded")

	t.Run("unary call, process gone", func(t *testing.T) {
		t.Parallel()
		client := &GRPCClient{client: &mockPluginServiceClient{executeProviderErr: gone}, pluginName: "exec"}
		_, err := client.ExecuteProvider(context.Background(), "shell", nil)
		require.Error(t, err)
		assert.Equal(t, "plugin exec exited unexpectedly while running shell: "+gone.Error(), err.Error())
		assert.ErrorIs(t, err, ErrPluginExited)
	})

	t.Run("unary call, deadline", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		client := &GRPCClient{client: &mockPluginServiceClient{executeProviderErr: slow}, pluginName: "exec"}
		_, err := client.ExecuteProvider(ctx, "shell", nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plugin exec did not respond within ")
		assert.True(t, strings.HasSuffix(err.Error(), " while running shell: "+slow.Error()))
		assert.InDelta(t, (30 * time.Second).Seconds(), durationWithin(t, err.Error()).Seconds(), 1, "the limit the caller gave")
		assert.ErrorIs(t, err, context.DeadlineExceeded)
	})

	t.Run("unary call, other transport error is untouched", func(t *testing.T) {
		t.Parallel()
		other := status.Error(codes.Internal, "oops")
		client := &GRPCClient{client: &mockPluginServiceClient{executeProviderErr: other}, pluginName: "exec"}
		_, err := client.ExecuteProvider(context.Background(), "shell", nil)
		assert.Equal(t, other, err)
	})

	t.Run("unary call, undecodable output", func(t *testing.T) {
		t.Parallel()
		client := &GRPCClient{
			client:     &mockPluginServiceClient{executeProviderResp: &proto.ExecuteProviderResponse{Output: []byte(`[1]`)}},
			pluginName: "exec",
		}
		_, err := client.ExecuteProvider(context.Background(), "shell", nil)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "plugin exec returned output that could not be decoded: ")
		assert.ErrorIs(t, err, ErrMalformedOutput)
	})

	t.Run("unary call, the plugin name defaults to the provider", func(t *testing.T) {
		t.Parallel()
		client := &GRPCClient{client: &mockPluginServiceClient{executeProviderErr: gone}}
		_, err := client.ExecuteProvider(context.Background(), "shell", nil)
		assert.Contains(t, err.Error(), "plugin shell exited unexpectedly while running shell")
	})

	t.Run("streaming call, process gone when the stream opens", func(t *testing.T) {
		t.Parallel()
		client := &GRPCClient{
			client: &mockPluginServiceClient{executeProviderStreamFunc: func(context.Context, *proto.ExecuteProviderRequest) (proto.PluginService_ExecuteProviderStreamClient, error) {
				return nil, gone
			}},
			pluginName: "exec",
		}
		err := client.ExecuteProviderStream(context.Background(), "shell", nil, func(StreamChunk) {})
		require.ErrorIs(t, err, ErrPluginExited)
		assert.Equal(t, "plugin exec exited unexpectedly while running shell: "+gone.Error(), err.Error())
	})

	t.Run("streaming call, process gone mid-stream", func(t *testing.T) {
		t.Parallel()
		client := &GRPCClient{
			client: &mockPluginServiceClient{executeProviderStreamFunc: func(context.Context, *proto.ExecuteProviderRequest) (proto.PluginService_ExecuteProviderStreamClient, error) {
				return &mockStreamClientError{err: gone}, nil
			}},
			pluginName: "exec",
		}
		err := client.ExecuteProviderStream(context.Background(), "shell", nil, func(StreamChunk) {})
		require.ErrorIs(t, err, ErrPluginExited)
		assert.Contains(t, err.Error(), "plugin exec exited unexpectedly while running shell: stream receive error: ")
	})

	t.Run("streaming call, deadline mid-stream", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		client := &GRPCClient{
			client: &mockPluginServiceClient{executeProviderStreamFunc: func(context.Context, *proto.ExecuteProviderRequest) (proto.PluginService_ExecuteProviderStreamClient, error) {
				return &mockStreamClientError{err: slow}, nil
			}},
			pluginName: "exec",
		}
		err := client.ExecuteProviderStream(ctx, "shell", nil, func(StreamChunk) {})
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Contains(t, err.Error(), "plugin exec did not respond within ")
		assert.Contains(t, err.Error(), " while running shell: stream receive error: ")
		assert.InDelta(t, (2 * time.Minute).Seconds(), durationWithin(t, err.Error()).Seconds(), 1, "the limit the caller gave")
	})

	t.Run("streaming call, an old plugin is still detected", func(t *testing.T) {
		t.Parallel()
		client := &GRPCClient{client: &mockPluginServiceClient{}, pluginName: "exec"}
		err := client.ExecuteProviderStream(context.Background(), "shell", nil, func(StreamChunk) {})
		assert.ErrorIs(t, err, ErrStreamingNotSupported)
	})

	t.Run("streaming call, undecodable result", func(t *testing.T) {
		t.Parallel()
		client := &GRPCClient{
			client:     &mockPluginServiceClient{executeProviderStreamFunc: streamOf(stdoutChunk("x"), resultChunk(`{"data":`, ""))},
			pluginName: "exec",
		}
		var stdout string
		err := client.ExecuteProviderStream(context.Background(), "shell", nil, func(c StreamChunk) { stdout += string(c.Stdout) })
		require.ErrorIs(t, err, ErrMalformedOutput)
		assert.Equal(t, "x", stdout, "the chunk before the bad result stays delivered")
	})
}

// What-if and dependency extraction report a plugin that exited or did not
// answer the way a provider call does: the message names the plugin and the
// provider, the underlying error stays in the chain, and the deadline message
// states the limit the caller gave.
func TestGRPCClient_WhatIfAndDependencyFailureMessages(t *testing.T) {
	t.Parallel()

	gone := status.Error(codes.Unavailable, "error reading from server: EOF")
	slow := status.Error(codes.DeadlineExceeded, "context deadline exceeded")

	calls := map[string]struct {
		serve func(err error) *mockPluginServiceClient
		call  func(ctx context.Context, c *GRPCClient) error
	}{
		"what-if": {
			serve: func(err error) *mockPluginServiceClient {
				return &mockPluginServiceClient{describeWhatIfErr: err}
			},
			call: func(ctx context.Context, c *GRPCClient) error {
				_, err := c.DescribeWhatIf(ctx, "shell", map[string]any{})
				return err
			},
		},
		"dependency extraction": {
			serve: func(err error) *mockPluginServiceClient {
				return &mockPluginServiceClient{extractDependenciesErr: err}
			},
			call: func(ctx context.Context, c *GRPCClient) error {
				_, err := c.ExtractDependencies(ctx, "shell", map[string]any{})
				return err
			},
		},
	}

	for callName, tc := range calls {
		t.Run(callName+", process gone", func(t *testing.T) {
			t.Parallel()
			client := &GRPCClient{client: tc.serve(gone), pluginName: "exec"}
			err := tc.call(context.Background(), client)
			require.Error(t, err)
			assert.Equal(t, "plugin exec exited unexpectedly while running shell: "+gone.Error(), err.Error())
			assert.ErrorIs(t, err, ErrPluginExited)
			assert.ErrorIs(t, err, gone, "the gRPC error stays in the chain")
			assert.Equal(t, exitcode.GeneralError, exitcode.GetCode(err))
		})

		t.Run(callName+", deadline", func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			client := &GRPCClient{client: tc.serve(slow), pluginName: "exec"}
			err := tc.call(ctx, client)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "plugin exec did not respond within ")
			assert.True(t, strings.HasSuffix(err.Error(), " while running shell: "+slow.Error()))
			assert.InDelta(t, (30 * time.Second).Seconds(), durationWithin(t, err.Error()).Seconds(), 1, "the limit the caller gave")
			assert.ErrorIs(t, err, context.DeadlineExceeded)
			assert.ErrorIs(t, err, slow, "the gRPC error stays in the chain")
			assert.Equal(t, exitcode.TimeoutError, exitcode.GetCode(err))
		})

		t.Run(callName+", deadline without a limit", func(t *testing.T) {
			t.Parallel()
			client := &GRPCClient{client: tc.serve(slow), pluginName: "exec"}
			err := tc.call(context.Background(), client)
			require.Error(t, err)
			assert.Equal(t, "plugin exec did not respond before the deadline while running shell: "+slow.Error(), err.Error())
			assert.ErrorIs(t, err, context.DeadlineExceeded)
		})

		t.Run(callName+", the plugin name defaults to the provider", func(t *testing.T) {
			t.Parallel()
			client := &GRPCClient{client: tc.serve(gone)}
			err := tc.call(context.Background(), client)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "plugin shell exited unexpectedly while running shell")
		})

		t.Run(callName+", other transport error is untouched", func(t *testing.T) {
			t.Parallel()
			other := status.Error(codes.Internal, "oops")
			client := &GRPCClient{client: tc.serve(other), pluginName: "exec"}
			assert.Equal(t, other, tc.call(context.Background(), client))
		})

		t.Run(callName+", an old plugin without the call is not a failure", func(t *testing.T) {
			t.Parallel()
			client := &GRPCClient{client: tc.serve(status.Error(codes.Unimplemented, "not implemented")), pluginName: "exec"}
			assert.NoError(t, tc.call(context.Background(), client))
		})
	}
}

// --- Client failure hook ---

// failingPlugin is a ProviderPlugin whose runtime calls all fail with err. It
// counts the calls it receives.
type failingPlugin struct {
	*MockProviderPlugin
	err   error
	calls atomic.Int32
}

func (f *failingPlugin) ExecuteProvider(context.Context, string, map[string]any) (*provider.Output, error) {
	f.calls.Add(1)
	return nil, f.err
}

func (f *failingPlugin) ExecuteProviderStream(context.Context, string, map[string]any, func(StreamChunk)) error {
	f.calls.Add(1)
	return f.err
}

func (f *failingPlugin) DescribeWhatIf(context.Context, string, map[string]any) (string, error) {
	f.calls.Add(1)
	return "", f.err
}

func (f *failingPlugin) ExtractDependencies(context.Context, string, map[string]any) ([]string, error) {
	f.calls.Add(1)
	return nil, f.err
}

// clientCalls are the calls a Client makes that run a provider, each against
// the provider "shell".
var clientCalls = map[string]func(ctx context.Context, c *Client) error{
	"ExecuteProvider": func(ctx context.Context, c *Client) error {
		_, err := c.ExecuteProvider(ctx, "shell", nil)
		return err
	},
	"ExecuteProviderStream": func(ctx context.Context, c *Client) error {
		return c.ExecuteProviderStream(ctx, "shell", nil, func(StreamChunk) {})
	},
	"DescribeWhatIf": func(ctx context.Context, c *Client) error {
		_, err := c.DescribeWhatIf(ctx, "shell", nil)
		return err
	},
	"ExtractDependencies": func(ctx context.Context, c *Client) error {
		_, err := c.ExtractDependencies(ctx, "shell", nil)
		return err
	},
}

func TestClient_FailureHook(t *testing.T) {
	t.Parallel()

	calls := map[string]func(c *Client) error{
		"ExecuteProvider": func(c *Client) error {
			_, err := c.ExecuteProvider(context.Background(), "p", nil)
			return err
		},
		"ExecuteProviderStream": func(c *Client) error {
			return c.ExecuteProviderStream(context.Background(), "p", nil, func(StreamChunk) {})
		},
		"DescribeWhatIf": func(c *Client) error {
			_, err := c.DescribeWhatIf(context.Background(), "p", nil)
			return err
		},
		"ExtractDependencies": func(c *Client) error {
			_, err := c.ExtractDependencies(context.Background(), "p", nil)
			return err
		},
	}

	failures := map[string]struct {
		err      error
		wantHook bool
	}{
		"process gone":        {err: status.Error(codes.Unavailable, "gone"), wantHook: true},
		"deadline":            {err: status.Error(codes.DeadlineExceeded, "slow"), wantHook: true},
		"context deadline":    {err: context.DeadlineExceeded, wantHook: true},
		"application error":   {err: errors.New("boom"), wantHook: false},
		"cancelled":           {err: status.Error(codes.Canceled, "stop"), wantHook: false},
		"internal error":      {err: status.Error(codes.Internal, "oops"), wantHook: false},
		"undecodable output":  {err: malformedOutputError("p", errors.New("eof")), wantHook: false},
		"stream without data": {err: streamEndedWithoutResultError("p"), wantHook: false},
	}

	for callName, call := range calls {
		for failName, f := range failures {
			t.Run(callName+"/"+failName, func(t *testing.T) {
				t.Parallel()
				client := NewClientFromPlugin(&failingPlugin{MockProviderPlugin: &MockProviderPlugin{}, err: f.err}, "p")
				var reported []error
				client.setFailureHook(func(err error) { reported = append(reported, err) })

				err := call(client)

				require.Error(t, err)
				assert.Equal(t, f.err, err, "the error is passed through unchanged")
				if f.wantHook {
					require.Len(t, reported, 1, "the hook was told once")
					assert.Equal(t, f.err, reported[0])
				} else {
					assert.Empty(t, reported)
				}
			})
		}
	}

	t.Run("a client without a hook is unaffected", func(t *testing.T) {
		t.Parallel()
		client := NewClientFromPlugin(&failingPlugin{MockProviderPlugin: &MockProviderPlugin{}, err: status.Error(codes.Unavailable, "gone")}, "p")
		_, err := client.ExecuteProvider(context.Background(), "p", nil)
		require.Error(t, err)
	})

	t.Run("a cleared hook is not called", func(t *testing.T) {
		t.Parallel()
		client := NewClientFromPlugin(&failingPlugin{MockProviderPlugin: &MockProviderPlugin{}, err: status.Error(codes.Unavailable, "gone")}, "p")
		var n atomic.Int32
		client.setFailureHook(func(error) { n.Add(1) })
		client.setFailureHook(nil)
		_, err := client.ExecuteProvider(context.Background(), "p", nil)
		require.Error(t, err)
		assert.Equal(t, int32(0), n.Load())
	})

	t.Run("a nil client is safe", func(t *testing.T) {
		t.Parallel()
		var client *Client
		client.setFailureHook(func(error) {})
		assert.NoError(t, client.observeFailure(nil))
		assert.EqualError(t, client.observeFailure(errors.New("x")), "x")
	})

	t.Run("a deadline that expires while queued is the same timeout, and not reported", func(t *testing.T) {
		t.Parallel()
		client := &Client{name: "exec"}
		err := client.queueFailure("shell", 5*time.Second, context.DeadlineExceeded)
		assert.Equal(t, "plugin exec did not respond within 5s while running shell: context deadline exceeded", err.Error())
		assert.ErrorIs(t, err, context.DeadlineExceeded)

		other := errors.New("other")
		assert.Same(t, other, client.queueFailure("shell", 5*time.Second, other), "any other error is left alone")
	})
}

func TestObserveFailures(t *testing.T) {
	t.Parallel()

	t.Run("a client that reports failures is wired", func(t *testing.T) {
		t.Parallel()
		client := NewClientFromPlugin(&failingPlugin{MockProviderPlugin: &MockProviderPlugin{}, err: status.Error(codes.Unavailable, "gone")}, "p")
		var n atomic.Int32
		observeFailures(client, func(error) { n.Add(1) })
		_, _ = client.ExecuteProvider(context.Background(), "p", nil)
		assert.Equal(t, int32(1), n.Load())
	})

	t.Run("a client that does not is skipped", func(t *testing.T) {
		t.Parallel()
		assert.NotPanics(t, func() { observeFailures(&fakePluginClient{}, func(error) {}) })
	})

	t.Run("a typed nil client is skipped", func(t *testing.T) {
		t.Parallel()
		var client *Client
		assert.NotPanics(t, func() { observeFailures(client, func(error) {}) })
	})
}

func TestRestateLimit(t *testing.T) {
	t.Parallel()

	slow := status.Error(codes.DeadlineExceeded, "context deadline exceeded")
	measured := wrapCallFailure("exec", "shell", 1200*time.Millisecond, slow)
	gone := wrapCallFailure("exec", "shell", 0, status.Error(codes.Unavailable, "gone"))

	t.Run("a timeout reports the limit the caller gave", func(t *testing.T) {
		t.Parallel()
		err := restateLimit(measured, 2*time.Second)
		assert.Equal(t, "plugin exec did not respond within 2s while running shell: "+slow.Error(), err.Error())
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.ErrorIs(t, err, slow, "the gRPC error stays in the chain")
		assert.Equal(t, exitcode.TimeoutError, exitcode.GetCode(err))
		assert.Contains(t, measured.Error(), "within 1.2s", "the original is not modified")
	})

	t.Run("nothing to restate leaves the error alone", func(t *testing.T) {
		t.Parallel()
		assert.Same(t, measured, restateLimit(measured, 0), "the caller had no deadline")
		assert.Same(t, measured, restateLimit(measured, 1200*time.Millisecond), "already the same limit")
		assert.NoError(t, restateLimit(nil, time.Second))
	})

	t.Run("only a transport timeout is restated", func(t *testing.T) {
		t.Parallel()
		assert.Same(t, gone, restateLimit(gone, time.Second), "a process exit has no limit")
		plain := errors.New("boom")
		assert.Same(t, plain, restateLimit(plain, time.Second))
	})

	t.Run("an error carrying more than the timeout is not rewritten", func(t *testing.T) {
		t.Parallel()
		outer := fmt.Errorf("outer context: %w", measured)
		assert.Equal(t, outer, restateLimit(outer, 2*time.Second))
	})
}

// A call that waits for its turn on the client before it reaches the plugin has
// less time left when the transport starts it. The timeout message states the
// limit the caller gave, not the remainder.
func TestClient_TimeoutMessageStatesTheCallersLimit(t *testing.T) {
	t.Parallel()

	slow := status.Error(codes.DeadlineExceeded, "context deadline exceeded")
	// The transport measured 500ms because the call had already waited.
	measured := wrapCallFailure("exec", "shell", 500*time.Millisecond, slow)

	for name, call := range clientCalls {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := NewClientFromPlugin(&failingPlugin{MockProviderPlugin: &MockProviderPlugin{}, err: measured}, "exec")
			var reported error
			client.setFailureHook(func(err error) { reported = err })
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()

			err := call(ctx, client)

			require.ErrorIs(t, err, context.DeadlineExceeded)
			assert.InDelta(t, (2 * time.Minute).Seconds(), durationWithin(t, err.Error()).Seconds(), 1, "the limit the caller gave")
			require.Error(t, reported)
			assert.Equal(t, err.Error(), reported.Error(), "the failure hook sees the same message")
		})
	}
}

// A call whose context has ended before the call is sent is the caller's timing,
// not the plugin's: the plugin is never asked, is not reported to the failure
// hook, and the call fails the way the caller's context says it ended. The
// client's turn is given back, so other runs are not held up behind it.
func TestClient_EndedContextIsNotSentToThePlugin(t *testing.T) {
	t.Parallel()

	timeout := status.Error(codes.DeadlineExceeded, "context deadline exceeded")

	newClient := func() (*Client, *failingPlugin, *atomic.Int32) {
		plug := &failingPlugin{MockProviderPlugin: &MockProviderPlugin{}, err: timeout}
		client := NewClientFromPlugin(plug, "exec")
		client.trackerSlot = newBrokerTrackerSlot()
		reported := &atomic.Int32{}
		client.setFailureHook(func(error) { reported.Add(1) })
		return client, plug, reported
	}

	for name, call := range clientCalls {
		t.Run(name+", deadline passed", func(t *testing.T) {
			t.Parallel()
			client, plug, reported := newClient()
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()

			err := call(ctx, client)

			require.Error(t, err)
			assert.Equal(t, "plugin exec did not respond before the deadline while running shell: context deadline exceeded", err.Error())
			assert.ErrorIs(t, err, context.DeadlineExceeded)
			assert.Equal(t, exitcode.TimeoutError, exitcode.GetCode(err))
			assert.Zero(t, plug.calls.Load(), "the plugin was never asked")
			assert.Zero(t, reported.Load(), "the plugin is not blamed")
		})

		t.Run(name+", cancelled", func(t *testing.T) {
			t.Parallel()
			client, plug, reported := newClient()
			ctx, cancel := context.WithCancel(context.Background())
			cancel()

			err := call(ctx, client)

			require.ErrorIs(t, err, context.Canceled)
			assert.Equal(t, exitcode.Interrupted, exitcode.GetCode(err))
			assert.Zero(t, plug.calls.Load(), "the plugin was never asked")
			assert.Zero(t, reported.Load())
		})

		t.Run(name+", the client's turn is given back", func(t *testing.T) {
			t.Parallel()
			client, _, _ := newClient()
			ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
			defer cancel()
			require.Error(t, call(ctx, client))

			// Another run, with its own tracker, takes its turn at once.
			next, cancelNext := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancelNext()
			start := time.Now()
			release, err := client.trackerSlot.acquire(next, redact.NewTracker())
			require.NoError(t, err)
			release()
			assert.Less(t, time.Since(start), time.Second)
		})
	}

	t.Run("a call with time left is sent", func(t *testing.T) {
		t.Parallel()
		client, plug, reported := newClient()
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		err := clientCalls["ExecuteProvider"](ctx, client)

		require.Error(t, err)
		assert.Equal(t, int32(1), plug.calls.Load(), "the plugin was asked")
		assert.Equal(t, int32(1), reported.Load(), "its own timeout is reported")
	})
}

// --- Dropping a retired entry ---

func TestPool_dropIfDrained(t *testing.T) {
	t.Parallel()

	newPool := func(t *testing.T) *Pool {
		t.Helper()
		p := NewPool(context.Background(), nil, provider.NewRegistry(), logr.Discard(), WithIdleTimeout(0))
		t.Cleanup(p.Shutdown)
		return p
	}
	entry := func(state entryState, refs int32) *poolEntry {
		return &poolEntry{state: state, refCount: refs}
	}

	tests := map[string]struct {
		state    entryState
		refs     int32
		replaced bool
		absent   bool
		want     bool
	}{
		"dead and unreferenced is dropped":      {state: entryDead, refs: 0, want: true},
		"dead but still referenced is kept":     {state: entryDead, refs: 2, want: false},
		"a live entry is kept":                  {state: entryReady, refs: 0, want: false},
		"a starting entry is kept":              {state: entryStarting, refs: 0, want: false},
		"a replaced entry is not touched":       {state: entryDead, refs: 0, replaced: true, want: false},
		"an entry the pool does not hold is ok": {state: entryDead, refs: 0, absent: true, want: false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newPool(t)
			e := entry(tt.state, tt.refs)
			switch {
			case tt.absent:
			case tt.replaced:
				p.entries["x"] = entry(entryReady, 0)
			default:
				p.entries["x"] = e
			}

			p.dropIfDrained("x", e)

			if tt.replaced {
				assert.True(t, p.Has("x"), "the replacement stays")
				return
			}
			assert.Equal(t, !tt.want && !tt.absent, p.Has("x"))
		})
	}

	t.Run("the last release of a dead entry drops it", func(t *testing.T) {
		t.Parallel()
		p := newPool(t)
		client := &fakePluginClient{}
		e := &poolEntry{state: entryDead, refCount: 2, client: client, pendingKill: true}
		p.entries["x"] = e

		p.Release("x")
		assert.True(t, p.Has("x"), "one reference is still held")
		assert.Equal(t, 0, client.killCount())

		p.Release("x")
		assert.False(t, p.Has("x"), "dropped with its last reference")
		assert.Equal(t, 1, client.killCount(), "and the process was stopped")
	})

	t.Run("releasing a live entry keeps it", func(t *testing.T) {
		t.Parallel()
		p := newPool(t)
		p.entries["x"] = &poolEntry{state: entryReady, refCount: 1}
		p.Release("x")
		assert.True(t, p.Has("x"))
	})
}

func TestVersionPool_markDeadAndDrop(t *testing.T) {
	t.Parallel()

	newPoolWithEntry := func(t *testing.T, state entryState, refs int32, client pluginClient, pending bool) (*VersionPool, *poolEntry) {
		t.Helper()
		vp := NewVersionPool(context.Background(), nil, nil)
		t.Cleanup(vp.Shutdown)
		version := semver.MustParse("1.0.0")
		e := &poolEntry{
			id:          identity.NewPluginIdentity("plugin", "official"),
			dep:         solution.PluginDependency{Name: "plugin", Catalog: "official", Kind: solution.PluginKindProvider},
			version:     version,
			state:       state,
			refCount:    refs,
			client:      client,
			pendingKill: pending,
		}
		vp.insert(e.id, version, e)
		return vp, e
	}

	t.Run("an entry that is not referenced is torn down and dropped", func(t *testing.T) {
		t.Parallel()
		client := &fakePluginClient{}
		vp, e := newPoolWithEntry(t, entryReady, 0, client, false)

		vp.callFailureHook(e)(errors.New("gone"))

		assert.Equal(t, 1, client.killCount())
		assert.Equal(t, 0, vp.Stats().Total)
		assert.Equal(t, entryDead, e.state)
		assert.EqualError(t, e.err, "gone")
	})

	t.Run("an entry still in use is torn down later", func(t *testing.T) {
		t.Parallel()
		client := &fakePluginClient{}
		vp, e := newPoolWithEntry(t, entryReady, 2, client, false)

		vp.callFailureHook(e)(errors.New("gone"))

		assert.Equal(t, 0, client.killCount(), "the process outlives the requests still using it")
		assert.Equal(t, 1, vp.Stats().Dead)
		assert.Equal(t, 1, vp.Stats().Total, "it is kept until its requests end")

		vp.releaseEntry(e)
		assert.Equal(t, 0, client.killCount())
		vp.releaseEntry(e)
		assert.Equal(t, 1, client.killCount(), "stopped by the last release")
		assert.Equal(t, 0, vp.Stats().Total, "and dropped with it")
	})

	t.Run("marking twice reports once", func(t *testing.T) {
		t.Parallel()
		client := &fakePluginClient{}
		vp, e := newPoolWithEntry(t, entryReady, 0, client, false)
		hook := vp.callFailureHook(e)

		hook(errors.New("first"))
		hook(errors.New("second"))

		assert.Equal(t, 1, client.killCount())
		assert.EqualError(t, e.err, "first", "the first failure is the one kept")
	})

	t.Run("a replaced entry is not dropped by a late report", func(t *testing.T) {
		t.Parallel()
		vp, old := newPoolWithEntry(t, entryDead, 0, nil, false)
		replacement := &poolEntry{id: old.id, version: old.version, state: entryReady}
		vp.store.Set(identity.IdentityWithVersion(old.id, old.version.String()), replacement)

		vp.dropIfDrained(old)

		assert.Equal(t, 1, vp.Stats().Total, "the replacement stays")
		assert.Equal(t, entryReady, replacement.state)
	})

	t.Run("an entry without a version is ignored", func(t *testing.T) {
		t.Parallel()
		vp, _ := newPoolWithEntry(t, entryReady, 0, nil, false)
		assert.NotPanics(t, func() { vp.dropIfDrained(&poolEntry{state: entryDead}) })
		assert.NotPanics(t, func() { vp.dropIfDrained(nil) })
		assert.Equal(t, 1, vp.Stats().Total)
	})

	t.Run("a dead entry that was dropped does not take its replacement with it", func(t *testing.T) {
		t.Parallel()
		vp, old := newPoolWithEntry(t, entryDead, 0, nil, false)
		ready := make(chan struct{})
		close(ready)
		old.ready = ready
		old.err = errors.New("gone")
		replacement := &poolEntry{id: old.id, version: old.version, state: entryReady, ready: ready}
		vp.store.Set(identity.IdentityWithVersion(old.id, old.version.String()), replacement)

		_, _, err := vp.waitForEntry(context.Background(), old.id, old, false)

		require.Error(t, err)
		assert.Equal(t, 1, vp.Stats().Total, "the replacement stays")
		assert.Equal(t, entryReady, replacement.state)
	})

	t.Run("a dead entry that is still stored is removed by the request that waited for it", func(t *testing.T) {
		t.Parallel()
		vp, old := newPoolWithEntry(t, entryDead, 0, nil, false)
		ready := make(chan struct{})
		close(ready)
		old.ready = ready
		old.err = errors.New("gone")

		_, _, err := vp.waitForEntry(context.Background(), old.id, old, false)

		require.Error(t, err)
		assert.Equal(t, 0, vp.Stats().Total)
	})
}

// While an entry's spawn is running its client and providers are not recorded
// yet, so the failure hook only notes the first failure; the spawn retires the
// entry with it. Nothing is torn down, and the entry is not dropped, so a
// request for the plugin waits for the spawn instead of starting another.
func TestFailureHook_DefersWhileTheEntryIsStarting(t *testing.T) {
	t.Parallel()

	first, second := errors.New("first"), errors.New("second")

	t.Run("an entry that is starting records the first failure", func(t *testing.T) {
		t.Parallel()
		e := &poolEntry{state: entryStarting}
		assert.True(t, e.deferStartFailure(first))
		assert.True(t, e.deferStartFailure(second))
		assert.Equal(t, first, e.startFailure)
		assert.Equal(t, entryStarting, e.state)
	})

	for name, state := range map[string]entryState{"ready": entryReady, "dead": entryDead} {
		t.Run("an entry that is "+name+" records nothing", func(t *testing.T) {
			t.Parallel()
			e := &poolEntry{state: state}
			assert.False(t, e.deferStartFailure(first))
			assert.NoError(t, e.startFailure)
		})
	}

	t.Run("Pool", func(t *testing.T) {
		t.Parallel()
		p := NewPool(context.Background(), nil, provider.NewRegistry(), logr.Discard(), WithIdleTimeout(0))
		t.Cleanup(p.Shutdown)
		client := &fakePluginClient{}
		e := &poolEntry{state: entryStarting, client: client}
		p.entries["x"] = e

		hook := p.callFailureHook("x", e)
		hook(first)
		hook(second)

		assert.Equal(t, entryStarting, e.state, "nothing is acted on while the spawn runs")
		assert.Equal(t, first, e.startFailure)
		assert.True(t, p.Has("x"), "the entry is not dropped")
		assert.Equal(t, 0, client.killCount())

		// The spawn retires the entry with the recorded failure.
		p.retire("x", e, e.startFailure)
		assert.Equal(t, entryDead, e.state)
		assert.Equal(t, first, e.err)
		assert.False(t, p.Has("x"), "dropped with nothing holding it")
		assert.Equal(t, 1, client.killCount(), "and its process stopped")
	})

	t.Run("VersionPool", func(t *testing.T) {
		t.Parallel()
		vp := NewVersionPool(context.Background(), nil, nil)
		t.Cleanup(vp.Shutdown)
		version := semver.MustParse("1.0.0")
		client := &fakePluginClient{}
		e := &poolEntry{
			id:      identity.NewPluginIdentity("plugin", "official"),
			dep:     solution.PluginDependency{Name: "plugin", Catalog: "official", Kind: solution.PluginKindProvider},
			version: version,
			state:   entryStarting,
			client:  client,
		}
		vp.insert(e.id, version, e)

		hook := vp.callFailureHook(e)
		hook(first)
		hook(second)

		assert.Equal(t, entryStarting, e.state, "nothing is acted on while the spawn runs")
		assert.Equal(t, first, e.startFailure)
		assert.Equal(t, 1, vp.Stats().Total, "the entry is not dropped")
		assert.Equal(t, 0, client.killCount())

		vp.retire(e, e.startFailure)
		assert.Equal(t, entryDead, e.state)
		assert.Equal(t, first, e.err)
		assert.Equal(t, 0, vp.Stats().Total, "dropped with nothing holding it")
		assert.Equal(t, 1, client.killCount(), "and its process stopped")
	})
}
