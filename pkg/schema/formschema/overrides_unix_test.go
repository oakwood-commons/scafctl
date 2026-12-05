// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build unix

package formschema_test

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoadOverrideFile_RejectsNamedPipeWithoutBlocking(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	fifoPath := filepath.Join(dir, "override.fifo")
	if err := syscall.Mkfifo(fifoPath, 0o600); err != nil {
		t.Skipf("mkfifo unsupported on filesystem: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := formschema.LoadOverrideFile(context.Background(), fifoPath)
		done <- err
	}()

	select {
	case err := <-done:
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
		assert.Contains(t, err.Error(), "must be a regular file")
	case <-time.After(2 * time.Second):
		t.Fatal("LoadOverrideFile blocked on a named pipe with no writer")
	}
}
