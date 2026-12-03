// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package input

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"time"
)

const boundedReadChunkSize = 4096

// InteractiveLineSupported reports whether this platform can read a full
// terminal line in a cancellation-safe way (no uninterruptible blocking
// read, no leftover reader after cancellation). Interactive logins check
// this before offering the paste-back prompt.
func InteractiveLineSupported() bool {
	return interactiveLineSupported
}

// ReadBoundedWithContext reads at most maxBytes from r until EOF or context
// cancellation without spawning background reader goroutines or closing
// caller-owned streams. Mid-read cancellation is supported on Unix *os.File
// descriptors and SetReadDeadline-capable readers; plain io.Reader values
// observe cancellation between chunk reads.
func ReadBoundedWithContext(ctx context.Context, r io.Reader, maxBytes int64) ([]byte, error) {
	if r == nil {
		return nil, os.ErrInvalid
	}
	if maxBytes <= 0 {
		return nil, nil
	}
	if ctx == nil || ctx.Done() == nil {
		return io.ReadAll(io.LimitReader(r, maxBytes))
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if data, handled, err := readPlatformFileBounded(ctx, r, maxBytes); handled {
		return data, err
	}

	return readDeadlineOrChunked(ctx, r, maxBytes)
}

func readDeadlineOrChunked(ctx context.Context, r io.Reader, maxBytes int64) ([]byte, error) {
	if dl, ok := r.(interface{ SetReadDeadline(time.Time) error }); ok {
		done := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(done)
			_ = dl.SetReadDeadline(time.Now())
		})
		defer func() {
			if !stop() {
				<-done
				_ = dl.SetReadDeadline(time.Time{})
			}
		}()
	}

	var out bytes.Buffer
	chunk := make([]byte, boundedReadChunkSize)
	for int64(out.Len()) < maxBytes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		rem := maxBytes - int64(out.Len())
		buf := chunk
		if rem < int64(len(buf)) {
			buf = buf[:rem]
		}
		n, err := r.Read(buf)
		if n > 0 {
			_, _ = out.Write(buf[:n])
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return out.Bytes(), nil
			}
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, err
		}
	}
	return out.Bytes(), nil
}
