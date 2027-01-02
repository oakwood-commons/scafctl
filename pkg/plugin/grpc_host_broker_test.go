// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/plugin/plugintestutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type fakeHostServiceBroker struct {
	acceptFn func(id uint32) (net.Listener, error)
	called   bool
	lastID   uint32
}

func (f *fakeHostServiceBroker) Accept(id uint32) (net.Listener, error) {
	f.called = true
	f.lastID = id
	return f.acceptFn(id)
}

type failingAcceptListener struct {
	err error
}

func (l *failingAcceptListener) Accept() (net.Conn, error) { return nil, l.err }
func (l *failingAcceptListener) Close() error              { return nil }
func (l *failingAcceptListener) Addr() net.Addr {
	return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0}
}

type failAfterOneAcceptListener struct {
	net.Listener
	accepted atomic.Bool
	failCh   chan struct{}
	err      error
}

func (l *failAfterOneAcceptListener) Accept() (net.Conn, error) {
	if l.accepted.CompareAndSwap(false, true) {
		return l.Listener.Accept()
	}
	<-l.failCh
	return nil, l.err
}

type recordingLogSink struct {
	mu       sync.Mutex
	messages []string
}

func (s *recordingLogSink) Init(logr.RuntimeInfo) {}
func (s *recordingLogSink) Enabled(int) bool      { return true }
func (s *recordingLogSink) Info(_ int, msg string, _ ...any) {
	s.mu.Lock()
	s.messages = append(s.messages, msg)
	s.mu.Unlock()
}

func (s *recordingLogSink) Error(_ error, msg string, _ ...any) {
	s.mu.Lock()
	s.messages = append(s.messages, msg)
	s.mu.Unlock()
}
func (s *recordingLogSink) WithValues(...any) logr.LogSink { return s }
func (s *recordingLogSink) WithName(string) logr.LogSink   { return s }

func (s *recordingLogSink) snapshot() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.messages...)
}

func ctxWithRecordingSink() (context.Context, *recordingLogSink) {
	sink := &recordingLogSink{}
	lgr := logr.New(sink)
	return logger.WithLogger(context.Background(), &lgr), sink
}

func captureStandardLogAndStderr(t *testing.T, fn func()) (stdLogOut, stderrOut string) {
	t.Helper()

	var logBuf syncBuffer
	origLogWriter := log.Default().Writer()
	log.SetOutput(&logBuf)
	defer log.SetOutput(origLogWriter)

	origStderr := os.Stderr
	r, w, err := os.Pipe()
	require.NoError(t, err)
	os.Stderr = w

	var stderrBuf bytes.Buffer
	copyDone := make(chan struct{})
	go func() {
		defer close(copyDone)
		_, _ = io.Copy(&stderrBuf, r)
	}()

	defer func() {
		os.Stderr = origStderr
		_ = w.Close()
		<-copyDone
		_ = r.Close()
	}()

	fn()

	os.Stderr = origStderr
	require.NoError(t, w.Close())
	<-copyDone
	require.NoError(t, r.Close())

	return logBuf.String(), stderrBuf.String()
}

func TestIsBenignBrokerAcceptError(t *testing.T) {
	t.Parallel()

	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()

	tests := []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{
			name: "nil error",
			ctx:  context.Background(),
			err:  nil,
			want: true,
		},
		{
			name: "broker closed message",
			ctx:  context.Background(),
			err:  errors.New("timeout while waiting for plugin: broker closed"),
			want: true,
		},
		{
			name: "bare broker closed message",
			ctx:  context.Background(),
			err:  errors.New("broker closed"),
			want: true,
		},
		{
			name: "net ErrClosed",
			ctx:  context.Background(),
			err:  net.ErrClosed,
			want: true,
		},
		{
			name: "canceled context treats accept failure as shutdown",
			ctx:  canceledCtx,
			err:  errors.New("transport is closing"),
			want: true,
		},
		{
			name: "unexpected accept error on active context",
			ctx:  context.Background(),
			err:  errors.New("permission denied"),
			want: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, isBenignBrokerAcceptError(tc.ctx, tc.err))
		})
	}
}

func TestServeHostService_Branches(t *testing.T) {
	t.Run("skips Accept when context is already canceled", func(t *testing.T) {
		baseCtx, sink := ctxWithRecordingSink()
		ctx, cancel := context.WithCancel(baseCtx)
		cancel()

		broker := &fakeHostServiceBroker{
			acceptFn: func(uint32) (net.Listener, error) {
				t.Fatal("Accept should not be called when ctx is already canceled")
				return nil, nil
			},
		}

		stdLog, stderr := captureStandardLogAndStderr(t, func() {
			serveHostService(ctx, broker, 7, HostServiceDeps{}, "HostService broker stopped")
		})
		assert.False(t, broker.called)
		assert.Empty(t, stdLog)
		assert.Empty(t, stderr)
		assert.Equal(t, []string{"HostService broker stopped"}, sink.snapshot())
	})

	t.Run("suppresses benign broker closed error without writing to standard logger", func(t *testing.T) {
		ctx, sink := ctxWithRecordingSink()
		broker := &fakeHostServiceBroker{
			acceptFn: func(uint32) (net.Listener, error) {
				return nil, errors.New("timeout while waiting for plugin: broker closed")
			},
		}

		stdLog, stderr := captureStandardLogAndStderr(t, func() {
			serveHostService(ctx, broker, 11, HostServiceDeps{}, "HostService broker stopped")
		})
		assert.True(t, broker.called)
		assert.Equal(t, uint32(11), broker.lastID)
		assert.Empty(t, stdLog)
		assert.Empty(t, stderr)
		assert.Equal(t, []string{"HostService broker stopped"}, sink.snapshot())
	})

	t.Run("logs unexpected accept failure via structured logger instead of global log", func(t *testing.T) {
		ctx, sink := ctxWithRecordingSink()
		broker := &fakeHostServiceBroker{
			acceptFn: func(uint32) (net.Listener, error) {
				return nil, errors.New("socket bind failed")
			},
		}

		stdLog, stderr := captureStandardLogAndStderr(t, func() {
			serveHostService(ctx, broker, 13, HostServiceDeps{}, "auth handler HostService broker stopped")
		})
		assert.Empty(t, stdLog)
		assert.Empty(t, stderr)
		assert.Equal(t, []string{
			"HostService broker accept failed",
			"auth handler HostService broker stopped",
		}, sink.snapshot())
	})

	t.Run("serves HostService RPCs and stops when context is canceled", func(t *testing.T) {
		var lc net.ListenConfig
		ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)

		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(auth.NewMockHandler("github")))
		deps := HostDepsFromAuthRegistry(reg)
		require.NotNil(t, deps)

		baseCtx, sink := ctxWithRecordingSink()
		ctx, cancel := context.WithCancel(baseCtx)
		defer cancel()

		broker := &fakeHostServiceBroker{
			acceptFn: func(uint32) (net.Listener, error) {
				return ln, nil
			},
		}

		var group hostServiceGroup
		group.start(ctx, broker, 21, *deps, "HostService broker stopped")

		conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()

		rpcCtx, rpcCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer rpcCancel()
		client := proto.NewHostServiceClient(conn)
		resp, err := client.ListAuthHandlers(rpcCtx, &proto.ListAuthHandlersRequest{})
		require.NoError(t, err)
		assert.Equal(t, []string{"github"}, resp.HandlerNames)

		group.wait()
		assert.Equal(t, []string{"HostService broker stopped"}, sink.snapshot())
	})

	t.Run("handles closed listener before context cancellation without logging serve error", func(t *testing.T) {
		var lc net.ListenConfig
		ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		require.NoError(t, ln.Close())

		ctx, sink := ctxWithRecordingSink()
		broker := &fakeHostServiceBroker{
			acceptFn: func(uint32) (net.Listener, error) {
				return ln, nil
			},
		}

		stdLog, stderr := captureStandardLogAndStderr(t, func() {
			serveHostService(ctx, broker, 29, HostServiceDeps{}, "HostService broker stopped")
		})
		assert.Empty(t, stdLog)
		assert.Empty(t, stderr)
		assert.Equal(t, []string{"HostService broker stopped"}, sink.snapshot())
	})

	t.Run("logs non-benign Serve failure via structured logger", func(t *testing.T) {
		ctx, sink := ctxWithRecordingSink()
		broker := &fakeHostServiceBroker{
			acceptFn: func(uint32) (net.Listener, error) {
				return &failingAcceptListener{err: errors.New("accept loop failed")}, nil
			},
		}

		stdLog, stderr := captureStandardLogAndStderr(t, func() {
			serveHostService(ctx, broker, 31, HostServiceDeps{}, "HostService broker stopped")
		})
		assert.Empty(t, stdLog)
		assert.Empty(t, stderr)
		assert.Equal(t, []string{
			"HostService server exited with error",
			"HostService broker stopped",
		}, sink.snapshot())
	})

	t.Run("stops existing reverse connections when listener fails after a successful RPC", func(t *testing.T) {
		var lc net.ListenConfig
		rawLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)

		failCh := make(chan struct{})
		ln := &failAfterOneAcceptListener{
			Listener: rawLn,
			failCh:   failCh,
			err:      errors.New("accept loop failed after connection"),
		}

		reg := auth.NewRegistry()
		require.NoError(t, reg.Register(auth.NewMockHandler("github")))
		deps := HostDepsFromAuthRegistry(reg)
		require.NotNil(t, deps)

		ctx, sink := ctxWithRecordingSink()
		broker := &fakeHostServiceBroker{
			acceptFn: func(uint32) (net.Listener, error) {
				return ln, nil
			},
		}

		servedDone := make(chan struct{})
		go func() {
			defer close(servedDone)
			serveHostService(ctx, broker, 33, *deps, "HostService broker stopped")
		}()

		conn, err := grpc.NewClient(rawLn.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()

		client := proto.NewHostServiceClient(conn)
		rpcCtx, rpcCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer rpcCancel()
		resp, err := client.ListAuthHandlers(rpcCtx, &proto.ListAuthHandlersRequest{})
		require.NoError(t, err)
		assert.Equal(t, []string{"github"}, resp.HandlerNames)

		close(failCh)
		select {
		case <-servedDone:
		case <-time.After(5 * time.Second):
			t.Fatal("serveHostService did not return after listener failure")
		}

		assert.Equal(t, []string{
			"HostService server exited with error",
			"HostService broker stopped",
		}, sink.snapshot())

		postStopCtx, postStopCancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer postStopCancel()
		_, err = client.ListAuthHandlers(postStopCtx, &proto.ListAuthHandlersRequest{})
		require.Error(t, err)
	})

	t.Run("nil hostServiceGroup methods are safe", func(t *testing.T) {
		var nilGroup *hostServiceGroup
		assert.NotPanics(t, nilGroup.cancelAll)
		assert.NotPanics(t, nilGroup.wait)

		var NilAuth *AuthHandlerClient
		assert.NotPanics(t, NilAuth.Kill)

		done := make(chan struct{})
		broker := &fakeHostServiceBroker{
			acceptFn: func(uint32) (net.Listener, error) {
				defer close(done)
				return nil, errors.New("broker closed")
			},
		}
		nilGroup.start(context.Background(), broker, 37, HostServiceDeps{}, "HostService broker stopped")
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatal("nilGroup.start did not invoke serveHostService")
		}
	})
}

func TestHostServiceBroker_NormalPluginExitWritesZeroStderr(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping plugin subprocess test in short mode")
	}

	provBin := plugintestutil.BuildFixture(t)
	authBin := buildTestAuthHandlerPlugin(t)

	plugintestutil.ClearAmbientSocketDir(t)
	t.Setenv("TMPDIR", shortTempDir(t))

	reg := auth.NewRegistry()
	require.NoError(t, reg.Register(auth.NewMockHandler("builtin-mock")))
	deps := HostDepsFromAuthRegistry(reg)
	require.NotNil(t, deps)

	stdLog, stderr := captureStandardLogAndStderr(t, func() {
		provClient, err := NewClient(provBin, WithHostDeps(deps))
		require.NoError(t, err)
		names, err := provClient.GetProviders(context.Background())
		require.NoError(t, err)
		assert.Equal(t, []string{plugintestutil.ProviderName}, names)
		provClient.Kill()

		provImmediate, err := NewClient(provBin, WithHostDeps(deps))
		require.NoError(t, err)
		provImmediate.Kill()

		authClient, err := NewAuthHandlerClient(authBin, WithHostDeps(deps), WithSecretScope("test-auth"))
		require.NoError(t, err)
		handlers, err := authClient.GetAuthHandlers(context.Background())
		require.NoError(t, err)
		require.Len(t, handlers, 1)
		status, err := authClient.GetStatus(context.Background(), handlers[0].Name)
		require.NoError(t, err)
		assert.False(t, status.Authenticated)
		authClient.Kill()

		authImmediate, err := NewAuthHandlerClient(authBin, WithHostDeps(deps), WithSecretScope("test-auth"))
		require.NoError(t, err)
		authImmediate.Kill()

		provCallback, err := NewClient(provBin, WithHostDeps(deps))
		require.NoError(t, err)
		require.NoError(t, provCallback.ConfigureProvider(context.Background(), plugintestutil.ProviderName, ProviderConfig{BinaryName: "scafctl"}))
		cbOut, err := provCallback.ExecuteProvider(context.Background(), plugintestutil.ProviderName, map[string]any{
			"action": plugintestutil.ActionAuthHandlers,
		})
		require.NoError(t, err)
		cbMap, ok := cbOut.Data.(map[string]any)
		require.True(t, ok)
		assert.Equal(t, []any{"builtin-mock"}, cbMap["handlers"])
		provCallback.Kill()
	})

	assert.Empty(t, stdLog, "starting and killing plugins with HostDeps must write zero bytes to log.Default()")
	assert.Empty(t, stderr, "starting and killing plugins with HostDeps must write zero bytes to stderr")
}

// blockingOnCtxSecretStore blocks Get until the server-side RPC context is
// canceled so tests verify server.Stop() cancels active callback RPC contexts.
type blockingOnCtxSecretStore struct {
	startedOnce  sync.Once
	started      chan struct{}
	canceledOnce sync.Once
	canceled     chan struct{}
}

func newBlockingOnCtxSecretStore() *blockingOnCtxSecretStore {
	return &blockingOnCtxSecretStore{
		started:  make(chan struct{}),
		canceled: make(chan struct{}),
	}
}

func (b *blockingOnCtxSecretStore) Get(ctx context.Context, _ string) ([]byte, error) {
	b.startedOnce.Do(func() { close(b.started) })
	<-ctx.Done()
	b.canceledOnce.Do(func() { close(b.canceled) })
	return nil, ctx.Err()
}

func (*blockingOnCtxSecretStore) Set(context.Context, string, []byte) error { return nil }
func (*blockingOnCtxSecretStore) Delete(context.Context, string) error      { return nil }
func (*blockingOnCtxSecretStore) List(context.Context) ([]string, error)    { return nil, nil }
func (*blockingOnCtxSecretStore) Exists(context.Context, string) (bool, error) {
	return false, nil
}
func (*blockingOnCtxSecretStore) Rotate(context.Context) error { return nil }
func (*blockingOnCtxSecretStore) KeyringBackend() string       { return "blocking" }

func TestServeHostService_UnfinishedCallbackTeardown(t *testing.T) {
	t.Run("context cancellation force-stops unfinished callback", func(t *testing.T) {
		var lc net.ListenConfig
		ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)

		store := newBlockingOnCtxSecretStore()
		deps := HostServiceDeps{SecretStore: store}

		baseCtx, sink := ctxWithRecordingSink()
		ctx, cancel := context.WithCancel(baseCtx)
		defer cancel()

		broker := &fakeHostServiceBroker{
			acceptFn: func(uint32) (net.Listener, error) { return ln, nil },
		}

		var group hostServiceGroup
		group.start(ctx, broker, 41, deps, "HostService broker stopped")

		conn, err := grpc.NewClient(ln.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()

		rpcErrCh := make(chan error, 1)
		go func() {
			_, rpcErr := proto.NewHostServiceClient(conn).GetSecret(context.Background(), &proto.GetSecretRequest{Name: "token"})
			rpcErrCh <- rpcErr
		}()

		select {
		case <-store.started:
		case <-time.After(5 * time.Second):
			t.Fatal("callback did not start")
		}

		waitDone := make(chan struct{})
		go func() {
			defer close(waitDone)
			group.wait()
		}()

		select {
		case <-waitDone:
		case <-time.After(2 * time.Second):
			t.Fatal("cancellation hung waiting on unfinished callback")
		}

		select {
		case <-store.canceled:
		case <-time.After(2 * time.Second):
			t.Fatal("server-side callback context was not canceled")
		}
		require.Error(t, <-rpcErrCh)
		assert.Equal(t, []string{"HostService broker stopped"}, sink.snapshot())
	})

	t.Run("listener failure force-stops unfinished callback", func(t *testing.T) {
		var lc net.ListenConfig
		rawLn, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)

		failCh := make(chan struct{})
		ln := &failAfterOneAcceptListener{
			Listener: rawLn,
			failCh:   failCh,
			err:      errors.New("listener failed mid-callback"),
		}

		store := newBlockingOnCtxSecretStore()
		deps := HostServiceDeps{SecretStore: store}
		ctx, sink := ctxWithRecordingSink()

		broker := &fakeHostServiceBroker{
			acceptFn: func(uint32) (net.Listener, error) { return ln, nil },
		}

		servedDone := make(chan struct{})
		go func() {
			defer close(servedDone)
			serveHostService(ctx, broker, 43, deps, "HostService broker stopped")
		}()

		conn, err := grpc.NewClient(rawLn.Addr().String(), grpc.WithTransportCredentials(insecure.NewCredentials()))
		require.NoError(t, err)
		defer func() { _ = conn.Close() }()

		rpcErrCh := make(chan error, 1)
		go func() {
			_, rpcErr := proto.NewHostServiceClient(conn).GetSecret(context.Background(), &proto.GetSecretRequest{Name: "token"})
			rpcErrCh <- rpcErr
		}()

		select {
		case <-store.started:
		case <-time.After(5 * time.Second):
			t.Fatal("callback did not start")
		}

		close(failCh)

		select {
		case <-servedDone:
		case <-time.After(2 * time.Second):
			t.Fatal("serveHostService hung on unfinished callback after listener failure")
		}

		select {
		case <-store.canceled:
		case <-time.After(2 * time.Second):
			t.Fatal("server-side callback context was not canceled")
		}
		require.Error(t, <-rpcErrCh)
		assert.Equal(t, []string{
			"HostService server exited with error",
			"HostService broker stopped",
		}, sink.snapshot())
	})
}
