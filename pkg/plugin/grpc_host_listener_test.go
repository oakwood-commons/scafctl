// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr/funcr"
	goplugin "github.com/hashicorp/go-plugin"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

// socketEntries lists what is left in dir, which the test dedicates to one
// plugin connection at a time, so anything present is a leftover.
func socketEntries(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name()+"("+e.Type().String()+")")
	}
	return names
}

// A plugin client that is killed right after it starts must leave no callback
// socket behind.
//
// The host serves HostService callbacks to the plugin on a unix socket that
// go-plugin's GRPCBroker.Accept creates. When the broker has already been
// closed, which is what Kill does first, Accept fails and returns WITHOUT
// closing the listener it created, so serving that listener from a goroutine
// that raced Kill left its socket file in the temp directory. The host now
// accepts the listener synchronously while the client is built and closes it
// itself when the client is stopped, so the result no longer depends on timing.
//
// The loop makes the race the test's subject: each iteration starts a client
// and stops it at once, with no call in between that would let the callback
// server finish starting. It runs in process through go-plugin's own test
// connection, so it needs no fixture binary.
func TestGRPCClient_KillRightAfterStartLeavesNoCallbackSocket(t *testing.T) {
	const iterations = 100

	tests := []struct {
		name   string
		plugin func() goplugin.Plugin
		// kill is the host's own cleanup, which runs after go-plugin has
		// closed the broker.
		kill func(dispensed any)
	}{
		{
			name:   "provider client",
			plugin: func() goplugin.Plugin { return &GRPCPlugin{Impl: &MockProviderPlugin{}, HostDeps: hostDepsWithStore()} },
			kill:   func(dispensed any) { (&Client{plugin: dispensed.(ProviderPlugin)}).Kill() },
		},
		{
			name: "auth handler client",
			plugin: func() goplugin.Plugin {
				return &AuthHandlerGRPCPlugin{Impl: &MockAuthHandlerPlugin{}, HostDeps: hostDepsWithStore()}
			},
			kill: func(dispensed any) { (&AuthHandlerClient{plugin: dispensed.(AuthHandlerPlugin)}).Kill() },
		},
	}
	pluginName := map[string]string{"provider client": PluginName, "auth handler client": AuthHandlerPluginName}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := shortTempDir(t)
			t.Setenv("TMPDIR", dir)
			name := pluginName[tt.name]

			for i := range iterations {
				client, _ := goplugin.TestPluginGRPCConn(t, false, map[string]goplugin.Plugin{name: tt.plugin()})
				dispensed, err := client.Dispense(name)
				require.NoError(t, err)

				// Closing the client closes the broker, as Kill does first, and
				// shuts the in-process plugin server down.
				require.NoError(t, client.Close())
				tt.kill(dispensed)

				// The connection's own sockets go away as it shuts down; what
				// outlives that is a leak.
				if !assert.Eventually(t, func() bool { return len(socketEntries(dir)) == 0 },
					3*time.Second, 5*time.Millisecond, "iteration %d", i) {
					t.Fatalf("iteration %d left behind: %v", i, socketEntries(dir))
				}
			}
		})
	}
}

// The callback listener exists as soon as the client does, and stopping the
// client removes it: a client that is never called still cleans up, and
// stopping twice is harmless.
func TestGRPCClient_CallbackListenerExistsFromStartAndIsRemovedOnStop(t *testing.T) {
	dir := shortTempDir(t)
	t.Setenv("TMPDIR", dir)

	plug := &GRPCPlugin{Impl: &MockProviderPlugin{}, HostDeps: hostDepsWithStore()}
	client, _ := goplugin.TestPluginGRPCConn(t, false, map[string]goplugin.Plugin{PluginName: plug})
	withoutCallbacks := len(socketEntries(dir)) // the connection's own server socket

	dispensed, err := client.Dispense(PluginName)
	require.NoError(t, err)
	assert.Len(t, socketEntries(dir), withoutCallbacks+1, "the callback listener is there once the client is built")

	stopper, ok := dispensed.(interface{ StopHostService() })
	require.True(t, ok)
	stopper.StopHostService()
	assert.Len(t, socketEntries(dir), withoutCallbacks, "stopping the client removes the callback socket")
	assert.NotPanics(t, stopper.StopHostService, "stopping twice is safe")

	require.NoError(t, client.Close())
}

// A client built without host dependencies has nothing to call back to: no
// listener is created and stopping it is a no-op.
func TestGRPCClient_NoHostDepsCreatesNoCallbackListener(t *testing.T) {
	dir := shortTempDir(t)
	t.Setenv("TMPDIR", dir)

	plug := &GRPCPlugin{Impl: &MockProviderPlugin{}}
	client, _ := goplugin.TestPluginGRPCConn(t, false, map[string]goplugin.Plugin{PluginName: plug})
	withoutCallbacks := len(socketEntries(dir))

	dispensed, err := client.Dispense(PluginName)
	require.NoError(t, err)
	assert.Len(t, socketEntries(dir), withoutCallbacks, "no host deps means no callback listener")
	assert.Zero(t, dispensed.(*GRPCClient).HostServiceID())
	assert.NotPanics(t, dispensed.(*GRPCClient).StopHostService)

	require.NoError(t, client.Close())
}

// hostStopWatchdog turns a hung stopHostService into a clear test failure
// instead of a suite-wide timeout. It sits well above the default bound, so a
// shortened bound that was ignored shows up as an elapsed-time failure first.
const hostStopWatchdog = 3 * hostServiceShutdownTimeout

// blockingHostService is a HostService whose GetSecret reports that a callback
// is in flight and then holds it until the server cancels it or the test
// releases it.
type blockingHostService struct {
	proto.UnimplementedHostServiceServer
	entered  chan struct{}
	released chan struct{}
	once     sync.Once
}

func newBlockingHostService() *blockingHostService {
	return &blockingHostService{entered: make(chan struct{}), released: make(chan struct{})}
}

// release lets the held callback return normally. It is safe to call more than once.
func (s *blockingHostService) release() {
	s.once.Do(func() { close(s.released) })
}

func (s *blockingHostService) GetSecret(ctx context.Context, _ *proto.GetSecretRequest) (*proto.GetSecretResponse, error) {
	close(s.entered)
	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.released:
		return &proto.GetSecretResponse{}, nil
	}
}

// listenCallbackSocket opens a unix listener in a fresh short directory.
// Closing the listener removes the socket file, as the broker's does.
func listenCallbackSocket(t *testing.T) (net.Listener, string) {
	t.Helper()
	sock := filepath.Join(shortTempDir(t), "cb.sock")
	var lc net.ListenConfig
	lis, err := lc.Listen(t.Context(), "unix", sock)
	require.NoError(t, err)
	return lis, sock
}

// serveInFlightCallback serves a blocking HostService through a
// hostCallbackServer with the given shutdown timeout, starts one callback
// against it, and returns once that callback is in flight. The error channel
// delivers the callback's outcome.
func serveInFlightCallback(t *testing.T, shutdownTimeout time.Duration) (*hostCallbackServer, string, *blockingHostService, <-chan error) {
	t.Helper()
	lis, sock := listenCallbackSocket(t)
	svc := newBlockingHostService()
	server := grpc.NewServer()
	proto.RegisterHostServiceServer(server, svc)
	h := &hostCallbackServer{
		shutdownTimeout: shutdownTimeout,
		listener:        lis,
		server:          server,
		done:            make(chan struct{}),
	}
	h.serve()
	t.Cleanup(h.stopHostService)
	t.Cleanup(svc.release)

	conn, err := grpc.NewClient("unix://"+sock, grpc.WithTransportCredentials(insecure.NewCredentials()))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })

	callErr := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*hostStopWatchdog)
		defer cancel()
		_, err := proto.NewHostServiceClient(conn).GetSecret(ctx, &proto.GetSecretRequest{Name: "any"})
		callErr <- err
	}()
	select {
	case <-svc.entered:
	case <-time.After(hostStopWatchdog):
		t.Fatal("the callback never reached the server")
	}
	return h, sock, svc, callErr
}

// stopInBackground runs stopHostService and returns a channel that closes
// when it returns.
func stopInBackground(h *hostCallbackServer) <-chan struct{} {
	stopped := make(chan struct{})
	go func() {
		h.stopHostService()
		close(stopped)
	}()
	return stopped
}

// A callback that never finishes must not hang Kill: once the graceful drain
// has had its full bound the server is forced down, which cancels the
// callback, and the listener -- with its socket file -- is still removed.
func TestHostCallbackServer_StopForcesShutdownWhenACallbackNeverFinishes(t *testing.T) {
	h, sock, _, callErr := serveInFlightCallback(t, 100*time.Millisecond)

	start := time.Now()
	stopped := stopInBackground(h)
	select {
	case <-stopped:
	case <-time.After(hostStopWatchdog):
		t.Fatal("stopHostService hung on a callback that never finishes")
	}
	elapsed := time.Since(start)

	assert.GreaterOrEqual(t, elapsed, h.shutdownTimeout, "the graceful drain was given its full bound before the server was forced down")
	assert.Less(t, elapsed, hostServiceShutdownTimeout, "the shortened bound applied, not the default")
	select {
	case err := <-callErr:
		assert.Error(t, err, "forcing the server down cancels the callback")
	case <-time.After(hostServiceShutdownTimeout):
		t.Fatal("the in-flight callback was never cancelled, so the server was not forced down")
	}
	assert.NoFileExists(t, sock, "the listener is closed even though the callback never finished")
}

// A callback that finishes while the server drains is allowed to: the
// graceful stop waits for it and nothing is forced down.
func TestHostCallbackServer_StopLetsAnInFlightCallbackFinish(t *testing.T) {
	// The bound is far beyond the test, so only a graceful stop can end it.
	h, sock, svc, callErr := serveInFlightCallback(t, time.Minute)

	stopped := stopInBackground(h)
	select {
	case <-stopped:
		t.Fatal("stopHostService returned while a callback was still in flight")
	case <-time.After(100 * time.Millisecond):
	}

	svc.release()
	select {
	case err := <-callErr:
		require.NoError(t, err, "the in-flight callback completed instead of being cut off")
	case <-time.After(hostStopWatchdog):
		t.Fatal("the released callback never returned")
	}
	select {
	case <-stopped:
	case <-time.After(hostStopWatchdog):
		t.Fatal("stopHostService did not return once the callback finished")
	}
	assert.NoFileExists(t, sock)
}

// A serve goroutine that never returns must not hang Kill either: the wait for
// it is bounded, and the listener is already closed by then.
func TestHostCallbackServer_StopGivesUpOnAServeGoroutineThatNeverReturns(t *testing.T) {
	lis, sock := listenCallbackSocket(t)
	h := &hostCallbackServer{
		shutdownTimeout: 100 * time.Millisecond,
		listener:        lis,
		server:          grpc.NewServer(),
		done:            make(chan struct{}), // nothing serves, so nothing ever closes it
	}

	start := time.Now()
	stopped := stopInBackground(h)
	select {
	case <-stopped:
	case <-time.After(hostStopWatchdog):
		t.Fatal("stopHostService hung on a serve goroutine that never returns")
	}
	elapsed := time.Since(start)

	assert.GreaterOrEqual(t, elapsed, h.shutdownTimeout, "the serve goroutine was given its full bound")
	assert.Less(t, elapsed, hostServiceShutdownTimeout, "the shortened bound applied, not the default")
	assert.NoFileExists(t, sock, "the listener was closed before the wait")
}

// Stopping logs one debug line per server, however many times Kill runs, and
// nothing at the default verbosity.
func TestHostCallbackServer_StopLogsOnceAtDebugVerbosity(t *testing.T) {
	tests := []struct {
		name      string
		verbosity int
		wantLines int
	}{
		{name: "debug verbosity logs the stop once", verbosity: 1, wantLines: 1},
		{name: "default verbosity stays quiet", verbosity: 0, wantLines: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lis, _ := listenCallbackSocket(t)
			// The sink runs on whichever goroutine logs, so mu guards lines.
			var (
				mu    sync.Mutex
				lines []string
			)
			h := &hostCallbackServer{
				shutdownTimeout: time.Second,
				serviceID:       7,
				log: funcr.New(func(_, args string) {
					mu.Lock()
					defer mu.Unlock()
					lines = append(lines, args)
				}, funcr.Options{Verbosity: tt.verbosity}),
				listener: lis,
				server:   grpc.NewServer(),
				done:     make(chan struct{}),
			}
			h.serve()

			h.stopHostService()
			h.stopHostService()

			mu.Lock()
			got := slices.Clone(lines)
			mu.Unlock()
			require.Len(t, got, tt.wantLines)
			if tt.wantLines > 0 {
				assert.Contains(t, got[0], "HostService callback server stopped")
				assert.Contains(t, got[0], `"serviceID"=7`)
			}
		})
	}
}
