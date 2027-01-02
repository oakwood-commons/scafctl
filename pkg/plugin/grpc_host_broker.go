// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugin

import (
	"context"
	"errors"
	"net"
	"slices"
	"strings"
	"sync"

	"github.com/oakwood-commons/scafctl-plugin-sdk/plugin/proto"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"google.golang.org/grpc"
)

// hostServiceBroker accepts a reverse gRPC connection for a brokered service ID.
// *plugin.GRPCBroker satisfies this interface.
type hostServiceBroker interface {
	Accept(id uint32) (net.Listener, error)
}

// hostServiceGroup tracks background HostService broker servers started for a
// plugin client so Kill cancels and waits for listener teardown before returning.
type hostServiceGroup struct {
	mu      sync.Mutex
	cancels []context.CancelFunc
	wg      sync.WaitGroup
}

func (g *hostServiceGroup) start(ctx context.Context, broker hostServiceBroker, hostServiceID uint32, deps HostServiceDeps, stoppedMsg string) {
	if g == nil {
		go serveHostService(ctx, broker, hostServiceID, deps, stoppedMsg)
		return
	}
	svcCtx, cancel := context.WithCancel(ctx)
	g.mu.Lock()
	g.cancels = append(g.cancels, cancel)
	g.wg.Add(1)
	g.mu.Unlock()
	go func() {
		defer g.wg.Done()
		defer cancel()
		serveHostService(svcCtx, broker, hostServiceID, deps, stoppedMsg)
	}()
}

func (g *hostServiceGroup) cancelAll() {
	if g == nil {
		return
	}
	g.mu.Lock()
	cancels := slices.Clone(g.cancels)
	g.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
}

func (g *hostServiceGroup) wait() {
	if g == nil {
		return
	}
	g.cancelAll()
	g.wg.Wait()
}

// isBenignBrokerAcceptError reports whether an error returned by broker.Accept
// reflects normal plugin or host shutdown rather than an actionable failure.
func isBenignBrokerAcceptError(ctx context.Context, err error) bool {
	if err == nil {
		return true
	}
	if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
		return true
	}
	return strings.Contains(strings.ToLower(err.Error()), "broker closed")
}

// serveHostService accepts a reverse gRPC connection on hostServiceID and
// serves HostServiceServer until ctx is canceled or Serve returns.
//
// Calling broker.Accept directly avoids GRPCBroker.AcceptAndServe writing
// benign broker-closed shutdown errors to Go's standard library logger when a
// plugin exits before the broker finishes advertising HostService.
func serveHostService(ctx context.Context, broker hostServiceBroker, hostServiceID uint32, deps HostServiceDeps, stoppedMsg string) {
	lgr := logger.FromContext(ctx)
	if ctx.Err() != nil {
		lgr.V(1).Info(stoppedMsg, "serviceID", hostServiceID)
		return
	}

	ln, err := broker.Accept(hostServiceID)
	if err != nil {
		if !isBenignBrokerAcceptError(ctx, err) {
			lgr.V(1).Info("HostService broker accept failed", "serviceID", hostServiceID, "error", err)
		}
		lgr.V(1).Info(stoppedMsg, "serviceID", hostServiceID)
		return
	}
	defer func() { _ = ln.Close() }()

	server := grpc.NewServer()
	proto.RegisterHostServiceServer(server, &HostServiceServer{Deps: deps})

	stopDone := make(chan struct{})
	watcherDone := make(chan struct{})
	go func() {
		defer close(watcherDone)
		select {
		case <-ctx.Done():
			server.Stop()
		case <-stopDone:
		}
	}()

	serveErr := server.Serve(ln)
	server.Stop()
	close(stopDone)
	<-watcherDone

	if serveErr != nil && !errors.Is(serveErr, grpc.ErrServerStopped) && !errors.Is(serveErr, net.ErrClosed) && ctx.Err() == nil {
		lgr.V(1).Info("HostService server exited with error", "serviceID", hostServiceID, "error", serveErr)
	}
	lgr.V(1).Info(stoppedMsg, "serviceID", hostServiceID)
}
