// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

//go:build linux || darwin

package input

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

// interactiveLineSupported reports whether this platform implements
// cancellation-safe terminal reads.
const interactiveLineSupported = true

// readPollInterval bounds how long each wait-for-input cycle blocks before
// re-checking ctx, so a canceled prompt stops within this delay.
const readPollInterval = 100 * time.Millisecond

// interactiveLineMaxLen caps accepted input so a runaway paste cannot grow
// the buffer unboundedly.
const interactiveLineMaxLen = 64 * 1024

// linePoller abstracts the low-level input primitives of an interactive read
// so the read loop can be tested without a real TTY.
type linePoller struct {
	// waitInput blocks until a byte may be readable (for at most
	// readPollInterval) and returns whether one is available now.
	waitInput func() (bool, error)
	// readByte reads one available byte.
	readByte func() (byte, error)
	// maxLen caps the accepted line length.
	maxLen int
	// eraseChar and killChar mirror the terminal's configured VERASE and VKILL
	// control characters when non-zero.
	eraseChar byte
	killChar  byte
}

// readInteractiveLineLoop reads one line via the poller, echoing typed
// characters to echo. It returns when the user presses Enter or ctx is
// canceled; between every wait/read step ctx is re-checked, so no input is
// consumed once the context is done (the caller's next reader sees whatever
// the terminal still holds).
func readInteractiveLineLoop(ctx context.Context, p linePoller, echo io.Writer) (string, error) {
	var line strings.Builder
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		ready, err := p.waitInput()
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			return "", fmt.Errorf("waiting for input: %w", err)
		}
		if !ready {
			continue // re-check ctx before waiting again
		}
		if ctx.Err() != nil {
			// Canceled while input became ready: do not consume it.
			return "", ctx.Err()
		}
		b, err := p.readByte()
		if err != nil {
			if errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EINTR) {
				continue
			}
			return "", fmt.Errorf("reading input: %w", err)
		}
		switch {
		case b == '\n' || b == '\r':
			_, _ = echo.Write([]byte{'\n'})
			return line.String(), nil
		case b == 0x04:
			// EOT (Ctrl+D) in non-canonical mode signals EOF on an empty line
			// and submits buffered characters when non-empty.
			if line.Len() == 0 {
				return "", io.EOF
			}
			_, _ = echo.Write([]byte{'\n'})
			return line.String(), nil
		case b == 0x15 || (p.killChar != 0 && p.killChar != 0xff && b == p.killChar):
			// VKILL (Ctrl+U by default): discard the entire current line.
			if s := line.String(); len(s) > 0 {
				runeCount := utf8.RuneCountInString(s)
				line.Reset()
				_, _ = echo.Write([]byte(strings.Repeat("\b \b", runeCount)))
			}
		case b == 0x7f || b == 0x08 || (p.eraseChar != 0 && p.eraseChar != 0xff && b == p.eraseChar):
			// VERASE / DEL / backspace: erase the trailing UTF-8 rune and one visual cell.
			if s := line.String(); len(s) > 0 {
				_, size := utf8.DecodeLastRuneInString(s)
				s = s[:len(s)-size]
				line.Reset()
				line.WriteString(s)
				_, _ = echo.Write([]byte{'\b', ' ', '\b'})
			}
		default:
			if line.Len() >= p.maxLen {
				return "", fmt.Errorf("input exceeds the maximum length of %d characters", p.maxLen)
			}
			line.WriteByte(b)
			_, _ = echo.Write([]byte{b})
		}
	}
}

// ReadInteractiveLine reads one line of terminal input from in (which must
// be an *os.File attached to a TTY), echoing typed characters to echo, and
// returns the line (without the newline) when the user presses Enter or
// ctx.Err() when ctx is canceled.
//
// Reads never block uninterruptibly: the terminal is placed in
// non-canonical mode with VMIN=0 (a read with no data returns immediately)
// and input availability is awaited with poll, so the loop checks ctx at
// readPollInterval cadence. Signal characters are left intact, so Ctrl+C
// still raises SIGINT through the host's existing login signal handler. On
// return -- success, error, or cancellation -- the original terminal mode is
// restored and any queued (unread) input is discarded, so no pending read
// survives a canceled prompt to steal the next reader's input.
func ReadInteractiveLine(ctx context.Context, in io.Reader, echo io.Writer) (string, error) {
	f, ok := in.(*os.File)
	if !ok || f == nil {
		return "", errors.New("interactive input requires a terminal file")
	}
	fd := int(f.Fd()) //nolint:gosec // Fd() fits in int on all supported platforms
	defer runtime.KeepAlive(f)

	oldState, err := unix.IoctlGetTermios(fd, ioctlReadTermios)
	if err != nil {
		return "", fmt.Errorf("preparing interactive input: %w", err)
	}
	// Non-canonical, no kernel echo: byte-at-a-time input so ctx is checked
	// between reads, with the caller performing echo (which also makes
	// backspace erasure possible).
	rawState := *oldState
	rawState.Lflag &^= unix.ICANON | unix.ECHO
	rawState.Lflag |= unix.ISIG
	rawState.Cc[unix.VMIN] = 0
	rawState.Cc[unix.VTIME] = 0
	if err := unix.IoctlSetTermios(fd, ioctlWriteTermios, &rawState); err != nil {
		return "", fmt.Errorf("preparing interactive input: %w", err)
	}
	defer func() {
		_ = unix.IoctlSetTermios(fd, ioctlWriteTermios, oldState)
		// Discard queued input so an abandoned prompt cannot leak its bytes
		// into the next reader's line.
		_ = flushInput(fd)
	}()

	poller := linePoller{
		waitInput: func() (bool, error) {
			nReady, err := unix.Poll([]unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}, int(readPollInterval.Milliseconds())) //nolint:gosec // fd fits in int32 on all supported platforms
			if err != nil {
				return false, err
			}
			return nReady > 0, nil
		},
		readByte: func() (byte, error) {
			buf := make([]byte, 1)
			n, err := unix.Read(fd, buf)
			if err != nil {
				return 0, err
			}
			if n == 0 {
				return 0, io.EOF
			}
			return buf[0], nil
		},
		maxLen:    interactiveLineMaxLen,
		eraseChar: oldState.Cc[unix.VERASE],
		killChar:  oldState.Cc[unix.VKILL],
	}
	line, err := readInteractiveLineLoop(ctx, poller, echo)
	if err != nil && ctx.Err() != nil {
		return "", ctx.Err()
	}
	return line, err
}

func readPlatformFileBounded(ctx context.Context, r io.Reader, maxBytes int64) ([]byte, bool, error) {
	f, ok := r.(*os.File)
	if !ok {
		return nil, false, nil
	}
	if f == nil {
		return nil, true, os.ErrInvalid
	}
	rc, err := f.SyscallConn()
	if err != nil {
		return nil, true, err
	}
	data, err := readRawConnBounded(ctx, rc, maxBytes)
	return data, true, err
}

func readRawConnBounded(ctx context.Context, rc syscall.RawConn, maxBytes int64) ([]byte, error) {
	var out bytes.Buffer
	chunk := make([]byte, boundedReadChunkSize)
	pollMs := int(readPollInterval.Milliseconds())

	for int64(out.Len()) < maxBytes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var (
			n        int
			eof      bool
			retry    bool
			innerErr error
		)
		ctrlErr := rc.Control(func(rawFD uintptr) {
			if rawFD > math.MaxInt32 {
				innerErr = errors.New("file descriptor exceeds int32 range")
				return
			}
			pfd := []unix.PollFd{{Fd: int32(rawFD), Events: unix.POLLIN}}
			nReady, pollErr := unix.Poll(pfd, pollMs)
			if pollErr != nil {
				if errors.Is(pollErr, unix.EINTR) {
					retry = true
					return
				}
				innerErr = pollErr
				return
			}
			if nReady == 0 {
				retry = true
				return
			}
			if err := ctx.Err(); err != nil {
				innerErr = err
				return
			}
			rem := maxBytes - int64(out.Len())
			buf := chunk
			if rem < int64(len(buf)) {
				buf = buf[:rem]
			}
			readN, readErr := unix.Read(int(rawFD), buf)
			if readN > 0 {
				n = readN
			}
			if readErr != nil {
				if errors.Is(readErr, unix.EINTR) || errors.Is(readErr, unix.EAGAIN) || errors.Is(readErr, unix.EWOULDBLOCK) {
					retry = true
					return
				}
				innerErr = readErr
				return
			}
			if readN == 0 {
				eof = true
			}
		})
		if ctrlErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, ctrlErr
		}
		if n > 0 {
			_, _ = out.Write(chunk[:n])
		}
		if innerErr != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, innerErr
		}
		if retry {
			continue
		}
		if eof {
			return out.Bytes(), nil
		}
	}
	return out.Bytes(), nil
}

func cancelFileRead(_ *os.File) bool {
	return false
}
