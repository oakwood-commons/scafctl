// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package input

import (
	"bytes"
	"context"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type testDeadlineReader struct {
	mu       sync.Mutex
	r        *bytes.Reader
	deadline time.Time
	entered  chan struct{}
	unblock  chan struct{}
	blocking bool
	once     sync.Once
}

func newTestDeadlineReader(data []byte, blocking bool) *testDeadlineReader {
	return &testDeadlineReader{
		r:        bytes.NewReader(data),
		entered:  make(chan struct{}),
		unblock:  make(chan struct{}),
		blocking: blocking,
	}
}

func (d *testDeadlineReader) Read(p []byte) (int, error) {
	if !d.blocking {
		return d.r.Read(p)
	}
	d.once.Do(func() { close(d.entered) })
	d.mu.Lock()
	ch := d.unblock
	d.mu.Unlock()
	<-ch
	return 0, os.ErrDeadlineExceeded
}

func (d *testDeadlineReader) SetReadDeadline(t time.Time) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.deadline = t
	if !t.IsZero() && !t.After(time.Now()) {
		select {
		case <-d.unblock:
		default:
			close(d.unblock)
		}
	} else if t.IsZero() {
		d.unblock = make(chan struct{})
	}
	return nil
}

func (d *testDeadlineReader) currentDeadline() time.Time {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.deadline
}

func TestReadBoundedWithContext_GuardCases(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	_, err := ReadBoundedWithContext(ctx, nil, 16)
	assert.ErrorIs(t, err, os.ErrInvalid)

	var nilFile *os.File
	_, err = ReadBoundedWithContext(ctx, nilFile, 16)
	assert.ErrorIs(t, err, os.ErrInvalid)

	data, err := ReadBoundedWithContext(ctx, strings.NewReader("ignored"), 0)
	require.NoError(t, err)
	assert.Nil(t, data)

	//nolint:staticcheck // intentionally verifies nil context fallback
	bgData, err := ReadBoundedWithContext(nil, strings.NewReader("abcdef"), 3)
	require.NoError(t, err)
	assert.Equal(t, []byte("abc"), bgData)

	canceledCtx, cancelNow := context.WithCancel(context.Background())
	cancelNow()
	_, err = ReadBoundedWithContext(canceledCtx, strings.NewReader("abcdef"), 3)
	assert.ErrorIs(t, err, context.Canceled)
}

func TestReadBoundedWithContext_OSFilePipeAndFiles(t *testing.T) {
	t.Parallel()

	t.Run("multi-chunk pipe read to EOF", func(t *testing.T) {
		t.Parallel()
		pr, pw, err := os.Pipe()
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = pw.Close()
			_ = pr.Close()
		})

		payload := bytes.Repeat([]byte("scafctl-pipe-chunk-"), 600) // > 10 KiB (> 2 chunks)
		go func() {
			_, _ = pw.Write(payload)
			_ = pw.Close()
		}()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		got, readErr := ReadBoundedWithContext(ctx, pr, int64(len(payload)+128))
		require.NoError(t, readErr)
		assert.Equal(t, payload, got)
	})

	t.Run("maxBytes cap does not overread subsequent bytes on shared pipe", func(t *testing.T) {
		t.Parallel()
		pr, pw, err := os.Pipe()
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = pw.Close()
			_ = pr.Close()
		})

		_, err = pw.WriteString("1234567890remainder\n")
		require.NoError(t, err)
		_ = pw.Close()

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		got, readErr := ReadBoundedWithContext(ctx, pr, 10)
		require.NoError(t, readErr)
		assert.Equal(t, "1234567890", string(got))

		rest, restErr := io.ReadAll(pr)
		require.NoError(t, restErr)
		assert.Equal(t, "remainder\n", string(rest))
	})

	t.Run("regular file and devnull read cleanly to EOF", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		tmpFile, err := os.CreateTemp(t.TempDir(), "bounded-read-*")
		require.NoError(t, err)
		_, err = tmpFile.WriteString("file-secret\n")
		require.NoError(t, err)
		_, err = tmpFile.Seek(0, io.SeekStart)
		require.NoError(t, err)
		t.Cleanup(func() { _ = tmpFile.Close() })

		got, err := ReadBoundedWithContext(ctx, tmpFile, 64)
		require.NoError(t, err)
		assert.Equal(t, "file-secret\n", string(got))

		devNull, err := os.Open(os.DevNull)
		require.NoError(t, err)
		t.Cleanup(func() { _ = devNull.Close() })

		empty, err := ReadBoundedWithContext(ctx, devNull, 64)
		require.NoError(t, err)
		assert.Empty(t, empty)
	})

	t.Run("closed file returns immediate error without hanging", func(t *testing.T) {
		t.Parallel()
		pr, pw, err := os.Pipe()
		require.NoError(t, err)
		_ = pw.Close()
		_ = pr.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()

		_, readErr := ReadBoundedWithContext(ctx, pr, 64)
		require.Error(t, readErr)
		assert.NotErrorIs(t, readErr, context.DeadlineExceeded)
	})
}

func TestReadBoundedWithContext_DeadlineAndPlainReaders(t *testing.T) {
	t.Parallel()

	t.Run("deadline-capable reader preserves caller deadline when not canceled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		payload := bytes.Repeat([]byte("abcd"), 1500) // 6000 bytes
		dr := newTestDeadlineReader(payload, false)
		preset := time.Now().Add(time.Hour)
		require.NoError(t, dr.SetReadDeadline(preset))

		got, err := ReadBoundedWithContext(ctx, dr, 5000)
		require.NoError(t, err)
		assert.Equal(t, payload[:5000], got)
		assert.Equal(t, preset, dr.currentDeadline(), "existing caller deadline must not be cleared when ctx did not cancel")
	})

	t.Run("deadline-capable reader synchronizes deadline reset on cancellation", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		dr := newTestDeadlineReader(nil, true)

		errCh := make(chan error, 1)
		go func() {
			_, err := ReadBoundedWithContext(ctx, dr, 64)
			errCh <- err
		}()

		<-dr.entered
		cancel()
		require.ErrorIs(t, <-errCh, context.Canceled)
		assert.True(t, dr.currentDeadline().IsZero(), "deadline must be cleared synchronously before returning")
	})

	t.Run("plain reader reads multi-chunk to EOF", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		payload := strings.Repeat("plain-reader-", 500)
		got, err := ReadBoundedWithContext(ctx, strings.NewReader(payload), int64(len(payload)+10))
		require.NoError(t, err)
		assert.Equal(t, payload, string(got))
	})
}
