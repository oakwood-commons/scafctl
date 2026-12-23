// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"net"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/hashicorp/go-plugin"
	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"google.golang.org/grpc"
)

// hostServiceShutdownTimeout is the default for
// hostCallbackServer.shutdownTimeout: how long stopHostService waits for the
// grpc server to drain in-flight callbacks and, separately, for the serve
// goroutine to return once the server is stopped and the listener is closed.
// Serve returns promptly once the listener closes; the bounds exist so a
// wedged server or callback can never hang Kill.
const hostServiceShutdownTimeout = 5 * time.Second

// hostCallbackServer serves HostService callbacks to a plugin on a listener
// the host itself owns, so the listener's lifetime is under our control.
//
// go-plugin's AcceptAndServe would create the same listener but leave its
// cleanup to the broker's shutdown path: the listener is created inside
// GRPCBroker.Accept, and when that call fails after the listener exists (the
// broker's stream Send can fail with "broker closed" while Client.Kill is
// running), nothing closes it, so its unix-socket file outlives the process.
// Owning the listener here makes the cleanup deterministic: stopHostService
// stops the gRPC server, closes the listener (which removes the socket file),
// and waits for the serve goroutine to finish.
//
// Only stopHostService stops the server. Like the AcceptAndServe goroutine it
// replaces, it is not tied to the plugin process's exit, so a client whose
// plugin died must still be killed to release its callback listener -- as
// every path that starts a plugin client must already do.
type hostCallbackServer struct {
	// shutdownTimeout bounds each of the two waits in stopHostService. It is
	// hostServiceShutdownTimeout unless a test shortens it.
	shutdownTimeout time.Duration
	// serviceID is the broker service ID the plugin dials; log carries the
	// debug line stopHostService emits.
	serviceID uint32
	log       logr.Logger

	// mu guards the fields below so concurrent Kill calls and a late
	// serve-loop return cannot race on them.
	mu       sync.Mutex
	listener net.Listener
	server   *grpc.Server
	done     chan struct{}
	// stopped tracks whether stop has already run (idempotent Kill).
	stopped bool
}

// startHostCallbackServer accepts the broker's callback listener and starts
// serving HostService on it in a tracked goroutine. When deps is nil no
// callback server is created (the plugin has nothing to dial back to) and
// nil is returned; callers must treat that as "no cleanup needed".
//
// Accept runs synchronously here: either it returns a listener the host now
// owns, or it returns an error and the plugin start fails cleanly with no
// listener created on our side (go-plugin may leave behind a socket file it
// created internally before failing, which the host cannot reach).
func startHostCallbackServer(ctx context.Context, broker *plugin.GRPCBroker, id uint32, deps *HostServiceDeps) (*hostCallbackServer, error) {
	if deps == nil {
		return nil, nil
	}
	listener, err := broker.Accept(id)
	if err != nil {
		return nil, err
	}
	// The server carries no TLS credentials because none of this package's
	// go-plugin clients enables AutoMTLS or a TLSConfig, so the broker has
	// none to apply. If a client ever does, pass the same credentials here, as
	// go-plugin's AcceptAndServe does for a TLS broker.
	server := grpc.NewServer()
	proto.RegisterHostServiceServer(server, &HostServiceServer{Deps: *deps})
	h := &hostCallbackServer{
		shutdownTimeout: hostServiceShutdownTimeout,
		serviceID:       id,
		log:             *logger.FromContext(ctx),
		listener:        listener,
		server:          server,
		done:            make(chan struct{}),
	}
	h.serve()
	return h, nil
}

// serve runs the gRPC server on the listener in a goroutine that closes done
// when it returns, so stopHostService can wait for it.
func (h *hostCallbackServer) serve() {
	go func() {
		defer close(h.done)
		// Serve returns once the listener is closed or the server is
		// stopped; its return is only a shutdown signal.
		_ = h.server.Serve(h.listener)
	}()
}

// stopHostService stops the callback server, closes its listener (removing
// the unix-socket file), and waits for the serve goroutine to finish. It is
// safe to call more than once and from multiple goroutines; later calls
// return without waiting again.
func (h *hostCallbackServer) stopHostService() {
	if h == nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.stopped {
		return
	}
	h.stopped = true

	// GracefulStop lets in-flight callbacks finish; closing the listener
	// afterwards unblocks any Accept the server still holds and removes the
	// socket file, which is the leak this whole type exists to prevent.
	drained := make(chan struct{})
	go func() {
		h.server.GracefulStop()
		close(drained)
	}()
	select {
	case <-drained:
	case <-time.After(h.shutdownTimeout):
		// In-flight callbacks refused to finish within the bound; force the
		// server down so Kill cannot hang on a wedged callback.
		h.server.Stop()
	}
	_ = h.listener.Close()

	// Wait (bounded) for the serve goroutine to return so no goroutine
	// outlives the plugin client it belonged to.
	select {
	case <-h.done:
	case <-time.After(h.shutdownTimeout):
		// Serve did not return even after the listener was closed; the
		// goroutine is stuck in the server (it will exit when the process
		// does). Nothing further can be done here without unbounded wait.
	}
	h.log.V(1).Info("HostService callback server stopped", "serviceID", h.serviceID)
}
