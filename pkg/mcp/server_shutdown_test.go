// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package mcp

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func reserveFreeLoopbackAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return addr
}

func TestServer_ServeSSE_ShutsDownOnContextCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, err := NewServer(
		WithServerLogger(logr.Discard()),
		WithServerRegistry(provider.NewRegistry()),
		WithServerContext(ctx),
	)
	require.NoError(t, err)
	defer srv.Close()

	addr := reserveFreeLoopbackAddr(t)
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ServeSSE(addr)
	}()

	time.Sleep(80 * time.Millisecond)
	cancel()

	select {
	case serveErr := <-errCh:
		assert.ErrorIs(t, serveErr, context.Canceled)
	case <-time.After(3 * time.Second):
		t.Fatal("ServeSSE did not shut down after context cancellation")
	}
}

func TestServer_ServeHTTP_ShutsDownOnContextCancel(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv, err := NewServer(
		WithServerLogger(logr.Discard()),
		WithServerRegistry(provider.NewRegistry()),
		WithServerContext(ctx),
	)
	require.NoError(t, err)
	defer srv.Close()

	addr := reserveFreeLoopbackAddr(t)
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ServeHTTP(addr)
	}()

	time.Sleep(80 * time.Millisecond)
	cancel()

	select {
	case serveErr := <-errCh:
		assert.ErrorIs(t, serveErr, context.Canceled)
	case <-time.After(3 * time.Second):
		t.Fatal("ServeHTTP did not shut down after context cancellation")
	}
}
