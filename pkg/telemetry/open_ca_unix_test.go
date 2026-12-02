// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package telemetry

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSetup_RejectsFIFOCAFileWithoutBlocking(t *testing.T) {
	fifoPath := filepath.Join(t.TempDir(), "ca.fifo")
	require.NoError(t, syscall.Mkfifo(fifoPath, 0o600))

	done := make(chan error, 1)
	go func() {
		_, err := Setup(context.Background(), Options{
			ServiceName:      "test-fifo",
			ExporterEndpoint: "https://127.0.0.1:4318",
			Protocol:         ProtocolHTTPProtobuf,
			CAFile:           fifoPath,
		})
		done <- err
	}()

	select {
	case err := <-done:
		require.Error(t, err)
		assert.Contains(t, err.Error(), "regular file")
	case <-time.After(2 * time.Second):
		t.Fatal("Setup blocked opening FIFO CA file")
	}
}
