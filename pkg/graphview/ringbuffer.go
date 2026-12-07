// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package graphview

import (
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"
)

// ansiEscapeRe matches CSI, OSC, and 2-byte ESC terminal control sequences so
// captured provider/subprocess streams cannot corrupt an active alt-screen TUI.
var ansiEscapeRe = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)|\x1b[@-Z\\-_]`)

func sanitizeCapturedLine(line string) string {
	if line == "" {
		return ""
	}
	cleaned := ansiEscapeRe.ReplaceAllString(line, "")
	var b strings.Builder
	b.Grow(len(cleaned))
	for _, r := range cleaned {
		// Keep printable runes and tabs; drop remaining C0/DEL/C1 control chars.
		if r == '\t' || (r >= 0x20 && r != 0x7f && (r < 0x80 || r >= 0xa0)) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func trimIncompleteUTF8(s string) string {
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

const (
	// DefaultOutputBufferLines is the default maximum number of lines retained
	// per action in interactive live-progress capture buffers.
	DefaultOutputBufferLines = 200

	// DefaultOutputBufferMaxLineBytes caps the byte length of any single captured
	// line so progress bars or unbounded single-line blobs cannot exhaust memory.
	DefaultOutputBufferMaxLineBytes = 4096

	// DefaultOutputPreviewLines is the default trailing line count used for
	// compact output previews when callers request a bounded tail.
	DefaultOutputPreviewLines = 20

	// DefaultInlineSummaryMaxChars caps single-line output previews shown inline
	// in live status summaries.
	DefaultInlineSummaryMaxChars = 80
)

// LineRingBufferOption configures a LineRingBuffer.
type LineRingBufferOption func(*LineRingBuffer)

// WithRingBufferMaxLineBytes overrides the per-line byte cap.
func WithRingBufferMaxLineBytes(n int) LineRingBufferOption {
	return func(b *LineRingBuffer) {
		if n > 0 {
			b.maxLineBytes = n
		}
	}
}

// WithRingBufferOnWrite registers a callback invoked outside the buffer lock
// after each non-empty Write call.
func WithRingBufferOnWrite(fn func()) LineRingBufferOption {
	return func(b *LineRingBuffer) {
		b.onWrite = fn
	}
}

// WithRingBufferRedact registers a redaction function applied when reading
// captured lines back out of the ring buffer.
func WithRingBufferRedact(fn func(string) string) LineRingBufferOption {
	return func(b *LineRingBuffer) {
		b.redactFn = fn
	}
}

// LineRingBuffer is a thread-safe io.Writer that captures streamed stdout/stderr
// into a fixed-capacity ring of lines. Older lines are evicted once capacity is
// exceeded so interactive TUI capture stays bounded in memory.
type LineRingBuffer struct {
	mu            sync.Mutex
	maxLines      int
	maxLineBytes  int
	ring          []string
	head          int
	count         int
	totalLines    int
	partial       strings.Builder
	partialCapped bool
	sawCR         bool
	onWrite       func()
	redactFn      func(string) string
}

// NewLineRingBuffer creates a LineRingBuffer retaining at most maxLines lines.
// Values <= 0 fall back to DefaultOutputBufferLines.
func NewLineRingBuffer(maxLines int, opts ...LineRingBufferOption) *LineRingBuffer {
	if maxLines <= 0 {
		maxLines = DefaultOutputBufferLines
	}
	b := &LineRingBuffer{
		maxLines:     maxLines,
		maxLineBytes: DefaultOutputBufferMaxLineBytes,
		ring:         make([]string, maxLines),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(b)
		}
	}
	return b
}

// Write appends p to the line ring buffer, splitting on '\n' and treating
// standalone '\r' (not followed by '\n') as an in-place line reset.
func (b *LineRingBuffer) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	b.mu.Lock()
	for _, ch := range p {
		switch ch {
		case '\n':
			b.sawCR = false
			b.commitLineLocked(b.partial.String())
			b.partial.Reset()
			b.partialCapped = false
		case '\r':
			b.sawCR = true
		default:
			if b.sawCR {
				// Standalone carriage return overwrites the current line (e.g., progress bars).
				b.partial.Reset()
				b.partialCapped = false
				b.sawCR = false
			}
			if !b.partialCapped {
				if b.partial.Len() >= b.maxLineBytes {
					prefix := trimIncompleteUTF8(b.partial.String())
					b.partial.Reset()
					b.partial.WriteString(prefix)
					b.partial.WriteString("...")
					b.partialCapped = true
				} else {
					_ = b.partial.WriteByte(ch)
				}
			}
		}
	}
	cb := b.onWrite
	b.mu.Unlock()

	if cb != nil {
		cb()
	}
	return len(p), nil
}

func (b *LineRingBuffer) commitLineLocked(line string) {
	if b.count < b.maxLines {
		idx := (b.head + b.count) % b.maxLines
		b.ring[idx] = line
		b.count++
	} else {
		b.ring[b.head] = line
		b.head = (b.head + 1) % b.maxLines
	}
	b.totalLines++
}

// Lines returns a chronological snapshot of all retained lines (including any
// non-empty trailing partial line), scrubbed with the configured redactor.
func (b *LineRingBuffer) Lines() []string {
	b.mu.Lock()
	total := b.count
	hasPartial := b.partial.Len() > 0
	if hasPartial {
		total++
	}
	if total == 0 {
		b.mu.Unlock()
		return nil
	}
	out := make([]string, 0, total)
	for i := range b.count {
		out = append(out, b.ring[(b.head+i)%b.maxLines])
	}
	if hasPartial {
		out = append(out, b.partial.String())
	}
	redactFn := b.redactFn
	b.mu.Unlock()

	for i, line := range out {
		line = sanitizeCapturedLine(line)
		if redactFn != nil {
			line = redactFn(line)
		}
		out[i] = line
	}
	return out
}

// String returns all retained lines joined with '\n'.
func (b *LineRingBuffer) String() string {
	lines := b.Lines()
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n")
}

// Tail returns up to the last n retained lines joined with '\n'.
// If n <= 0, all retained lines are returned.
func (b *LineRingBuffer) Tail(n int) string {
	lines := b.Lines()
	if len(lines) == 0 {
		return ""
	}
	if n > 0 && len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// LastNonEmptyLine returns the most recent non-blank captured line, trimmed.
func (b *LineRingBuffer) LastNonEmptyLine() string {
	lines := b.Lines()
	for i := len(lines) - 1; i >= 0; i-- {
		if trimmed := strings.TrimSpace(lines[i]); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

// LineCount returns the number of lines currently retained in the buffer.
func (b *LineRingBuffer) LineCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	n := b.count
	if b.partial.Len() > 0 {
		n++
	}
	return n
}

// Truncated reports whether older lines have been evicted due to capacity limits.
func (b *LineRingBuffer) Truncated() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.totalLines > b.maxLines
}
