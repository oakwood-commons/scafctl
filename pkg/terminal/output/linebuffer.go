// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package output

import (
	"bytes"
	"errors"
	"io"
	"strings"
	"sync"
)

// DefaultMaxLineBufferBytes bounds how many bytes a LineBufferedWriter buffers
// without seeing a newline before flushing early. This prevents unbounded memory
// growth from carriage-return progress bars or long streaming lines.
const DefaultMaxLineBufferBytes = 64 * 1024

// LineBufferedWriter buffers partial writes until a newline ('\n') arrives,
// flushing complete newline-terminated chunks in a single dst.Write call so
// concurrent writers sharing a destination stream never interleave sub-line
// fragments onto the same line.
type LineBufferedWriter struct {
	mu          sync.Mutex
	dst         io.Writer
	buf         []byte
	maxBuf      int
	atLineStart bool
	owner       string
	hasOwner    bool
}

// NewLineBufferedWriter wraps dst with line buffering capped at maxBufferBytes.
// When maxBufferBytes is non-positive, DefaultMaxLineBufferBytes is used.
// When dst is nil, writes are discarded.
func NewLineBufferedWriter(dst io.Writer, maxBufferBytes int) *LineBufferedWriter {
	if dst == nil {
		dst = io.Discard
	}
	if maxBufferBytes <= 0 {
		maxBufferBytes = DefaultMaxLineBufferBytes
	}
	return &LineBufferedWriter{
		dst:         dst,
		maxBuf:      maxBufferBytes,
		atLineStart: true,
	}
}

func newOwnedLineBufferedWriter(dst io.Writer, maxBufferBytes int, owner string) *LineBufferedWriter {
	lw := NewLineBufferedWriter(dst, maxBufferBytes)
	lw.owner = owner
	lw.hasOwner = true
	return lw
}

// Write appends p and flushes all complete newline-terminated lines (up to and
// including the last '\n') in a single write to the underlying destination.
// If the retained tail reaches maxBufferBytes without a newline, it is flushed
// early to bound memory.
func (l *LineBufferedWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	l.buf = append(l.buf, p...)

	if lastNL := bytes.LastIndexByte(l.buf, '\n'); lastNL >= 0 {
		n, err := l.writeLocked(l.buf[:lastNL+1])
		l.consumeLocked(n)
		if err != nil {
			return len(p), err
		}
	}

	if len(l.buf) >= l.maxBuf {
		n, err := l.writeLocked(l.buf)
		l.consumeLocked(n)
		if err != nil {
			return len(p), err
		}
	}

	return len(p), nil
}

// Flush writes any buffered trailing bytes that did not end in a newline.
func (l *LineBufferedWriter) Flush() error {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.flushLocked()
}

// WriteDirectiveLine flushes any buffered bytes first and emits a CI directive
// on its own column-0 line.
func (l *LineBufferedWriter) WriteDirectiveLine(line string) error {
	trimmed := strings.TrimRight(line, "\r\n")
	if trimmed == "" {
		return nil
	}

	l.mu.Lock()
	defer l.mu.Unlock()

	if err := l.flushLocked(); err != nil {
		return err
	}
	if dlw, ok := l.dst.(interface{ WriteDirectiveLine(string) error }); ok {
		if err := dlw.WriteDirectiveLine(trimmed); err != nil {
			return err
		}
		l.atLineStart = true
		return nil
	}
	if !l.atLineStart {
		if _, err := l.writeLocked([]byte{'\n'}); err != nil {
			return err
		}
	}
	_, err := l.writeLocked([]byte(trimmed + "\n"))
	return err
}

func (l *LineBufferedWriter) consumeLocked(n int) {
	if n <= 0 {
		return
	}
	if n >= len(l.buf) {
		l.buf = l.buf[:0]
		return
	}
	rem := len(l.buf) - n
	copy(l.buf, l.buf[n:])
	l.buf = l.buf[:rem]
}

func (l *LineBufferedWriter) flushLocked() error {
	if len(l.buf) == 0 {
		return nil
	}
	n, err := l.writeLocked(l.buf)
	l.consumeLocked(n)
	return err
}

func (l *LineBufferedWriter) writeLocked(data []byte) (int, error) {
	if len(data) == 0 {
		return 0, nil
	}
	var (
		n   int
		err error
	)
	if l.hasOwner {
		if ow, ok := l.dst.(interface {
			WriteOwned(owner string, p []byte) (int, error)
		}); ok {
			n, err = ow.WriteOwned(l.owner, data)
		} else {
			n, err = l.dst.Write(data)
		}
	} else {
		n, err = l.dst.Write(data)
	}
	if n > 0 && n <= len(data) {
		l.atLineStart = bytes.HasSuffix(data[:n], []byte{'\n'})
	}
	if err != nil {
		return n, err
	}
	if n < len(data) {
		return n, io.ErrShortWrite
	}
	return n, nil
}

// lockedLineWriter serializes concurrent flushes and directives targeting the
// same underlying destination writer while sharing line-start and partial-owner
// tracking across sibling LineBufferedWriters.
type lockedLineWriter struct {
	mu              sync.Mutex
	dst             io.Writer
	atLineStart     bool
	partialOwner    string
	hasPartialOwner bool
}

func wrapLockedLineWriter(dst io.Writer) *lockedLineWriter {
	if dst == nil {
		return nil
	}
	return &lockedLineWriter{
		dst:         dst,
		atLineStart: true,
	}
}

func (s *lockedLineWriter) Write(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.atLineStart && s.hasPartialOwner {
		if _, err := s.dst.Write([]byte{'\n'}); err != nil {
			return 0, err
		}
		s.atLineStart = true
		s.partialOwner = ""
		s.hasPartialOwner = false
	}

	n, err := s.dst.Write(p)
	if n > 0 && n <= len(p) {
		s.atLineStart = bytes.HasSuffix(p[:n], []byte{'\n'})
		if s.atLineStart {
			s.partialOwner = ""
			s.hasPartialOwner = false
		}
	}
	return n, err
}

func (s *lockedLineWriter) WriteOwned(owner string, p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.atLineStart && s.hasPartialOwner && s.partialOwner != owner {
		if _, err := s.dst.Write([]byte{'\n'}); err != nil {
			return 0, err
		}
		s.atLineStart = true
		s.partialOwner = ""
		s.hasPartialOwner = false
	}

	n, err := s.dst.Write(p)
	if n > 0 && n <= len(p) {
		s.atLineStart = bytes.HasSuffix(p[:n], []byte{'\n'})
		if s.atLineStart {
			s.partialOwner = ""
			s.hasPartialOwner = false
		} else {
			s.partialOwner = owner
			s.hasPartialOwner = true
		}
	}
	return n, err
}

func (s *lockedLineWriter) WriteDirectiveLine(line string) error {
	trimmed := strings.TrimRight(line, "\r\n")
	if trimmed == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if dlw, ok := s.dst.(interface{ WriteDirectiveLine(string) error }); ok {
		if err := dlw.WriteDirectiveLine(trimmed); err != nil {
			return err
		}
		s.atLineStart = true
		s.partialOwner = ""
		s.hasPartialOwner = false
		return nil
	}
	if !s.atLineStart {
		if _, err := s.dst.Write([]byte{'\n'}); err != nil {
			return err
		}
		s.atLineStart = true
		s.partialOwner = ""
		s.hasPartialOwner = false
	}
	target := trimmed + "\n"
	n, err := io.WriteString(s.dst, target)
	if n > 0 && n <= len(target) {
		s.atLineStart = target[n-1] == '\n'
		if s.atLineStart {
			s.partialOwner = ""
			s.hasPartialOwner = false
		}
	}
	return err
}

type bufferedStreamPair struct {
	out    *LineBufferedWriter
	errOut *LineBufferedWriter
}

// LineStreamGroup maintains isolated line-buffered out/errOut writer pairs
// keyed by action or iteration name backed by synchronized shared destination
// writers.
type LineStreamGroup struct {
	mu      sync.Mutex
	baseOut *lockedLineWriter
	baseErr *lockedLineWriter
	maxBuf  int
	pairs   map[string]*bufferedStreamPair
}

// NewLineStreamGroup creates a LineStreamGroup backed by baseOut and baseErr.
// Writes and CI directive alignment onto baseOut and baseErr are serialized so
// concurrent callers sharing an unsynchronized io.Writer never race or
// interleave sub-line fragments.
func NewLineStreamGroup(baseOut, baseErr io.Writer) *LineStreamGroup {
	lockedOut := wrapLockedLineWriter(baseOut)
	var lockedErr *lockedLineWriter
	if SameUnderlyingWriter(baseOut, baseErr) {
		lockedErr = lockedOut
	} else {
		lockedErr = wrapLockedLineWriter(baseErr)
	}
	return &LineStreamGroup{
		baseOut: lockedOut,
		baseErr: lockedErr,
		maxBuf:  DefaultMaxLineBufferBytes,
		pairs:   make(map[string]*bufferedStreamPair),
	}
}

// StreamsFor returns isolated line-buffered out and errOut writers for key,
// creating them on first access.
func (g *LineStreamGroup) StreamsFor(key string) (io.Writer, io.Writer) {
	if g == nil || (g.baseOut == nil && g.baseErr == nil) {
		return nil, nil
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	if existing, ok := g.pairs[key]; ok {
		return writerOrNil(existing.out), writerOrNil(existing.errOut)
	}

	pair := &bufferedStreamPair{}
	if g.baseOut != nil {
		pair.out = newOwnedLineBufferedWriter(g.baseOut, g.maxBuf, key)
	}
	if g.baseErr != nil {
		pair.errOut = newOwnedLineBufferedWriter(g.baseErr, g.maxBuf, key)
	}
	g.pairs[key] = pair
	return writerOrNil(pair.out), writerOrNil(pair.errOut)
}

// FlushAll flushes partial trailing output across all tracked writer pairs.
func (g *LineStreamGroup) FlushAll() error {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	entries := make([]*bufferedStreamPair, 0, len(g.pairs))
	for _, entry := range g.pairs {
		entries = append(entries, entry)
	}
	g.mu.Unlock()

	var errs []error
	for _, entry := range entries {
		if entry.out != nil {
			if err := entry.out.Flush(); err != nil {
				errs = append(errs, err)
			}
		}
		if entry.errOut != nil {
			if err := entry.errOut.Flush(); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func writerOrNil(lw *LineBufferedWriter) io.Writer {
	if lw == nil {
		return nil
	}
	return lw
}
