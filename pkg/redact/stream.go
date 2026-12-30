// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package redact

import (
	"bytes"
	"io"
	"strings"
	"sync"
	"unicode/utf8"
)

// StreamWriter wraps an io.Writer and scrubs tracked secrets across arbitrary
// Write chunk boundaries by retaining a rolling holdback tail of maxSecretLen-1
// bytes. Call Flush when the producer finishes to emit any remaining buffered
// bytes after final redaction.
type StreamWriter struct {
	mu             sync.Mutex
	w              io.Writer
	tracker        *Tracker
	displayTracker *Tracker
	shortTokens    []string
	maxShortLen    int
	hasShortMulti  bool
	emitMasks      bool
	atLineStart    bool
	prevWordRune   bool
	buf            []byte
}

// NewStreamWriter wraps w with chunk-boundary-safe secret redaction backed by tracker.
// If w is nil, NewStreamWriter returns nil.
func NewStreamWriter(w io.Writer, tracker *Tracker) *StreamWriter {
	return NewStreamWriterWithMasks(w, tracker, false)
}

// NewStreamWriterWithValues wraps w with chunk-boundary-safe secret redaction
// combining dynamic tracker secrets with exact sensitive values (including
// numeric scalars and strings shorter than MinSecretLength).
// If w is nil, NewStreamWriterWithValues returns nil.
func NewStreamWriterWithValues(w io.Writer, tracker *Tracker, sensitiveValues []any) *StreamWriter {
	return NewStreamWriterWithMasksAndValues(w, tracker, false, sensitiveValues)
}

// NewStreamWriterWithMasksAndValues wraps w with chunk-boundary-safe secret
// redaction combining dynamic tracker secrets, optional GitHub Actions
// ::add-mask:: directives, and exact sensitive values.
// If w is nil, NewStreamWriterWithMasksAndValues returns nil.
func NewStreamWriterWithMasksAndValues(w io.Writer, tracker *Tracker, emitMasks bool, sensitiveValues []any) *StreamWriter {
	if w == nil {
		return nil
	}
	shortTokens := extractShortTokens(sensitiveValues)
	maxShortLen := 0
	hasShortMulti := false
	for _, tok := range shortTokens {
		if len(tok) > maxShortLen {
			maxShortLen = len(tok)
		}
		if strings.ContainsAny(tok, "\r\n") {
			hasShortMulti = true
		}
	}
	return &StreamWriter{
		w:              w,
		tracker:        tracker.Root(),
		displayTracker: NewDisplayTracker(sensitiveValues),
		shortTokens:    shortTokens,
		maxShortLen:    maxShortLen,
		hasShortMulti:  hasShortMulti,
		emitMasks:      emitMasks,
		atLineStart:    true,
	}
}

// NewStreamWriterWithMasks wraps w with chunk-boundary-safe secret redaction and,
// when emitMasks is true, lazily emits GitHub Actions ::add-mask:: commands on w
// before forwarding streamed bytes whenever tracked secrets exist.
func NewStreamWriterWithMasks(w io.Writer, tracker *Tracker, emitMasks bool) *StreamWriter {
	if w == nil {
		return nil
	}
	return &StreamWriter{
		w:           w,
		tracker:     tracker.Root(),
		emitMasks:   emitMasks,
		atLineStart: true,
	}
}

func (s *StreamWriter) writeBytesLocked(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	if _, err := s.w.Write(b); err != nil {
		return err
	}
	s.atLineStart = b[len(b)-1] == '\n'
	lastRune, _ := utf8.DecodeLastRune(b)
	s.prevWordRune = lastRune != utf8.RuneError && isWordRune(lastRune)
	return nil
}

func (s *StreamWriter) writeStringLocked(str string) error {
	if str == "" {
		return nil
	}
	if _, err := io.WriteString(s.w, str); err != nil {
		return err
	}
	s.atLineStart = str[len(str)-1] == '\n'
	lastRune, _ := utf8.DecodeLastRuneInString(str)
	s.prevWordRune = lastRune != utf8.RuneError && isWordRune(lastRune)
	return nil
}

func (s *StreamWriter) hasActiveSecretsLocked() bool {
	if s.tracker != nil && s.tracker.MaxSecretLen() > 0 {
		return true
	}
	if s.displayTracker != nil && s.displayTracker.MaxSecretLen() > 0 {
		return true
	}
	return len(s.shortTokens) > 0
}

func (s *StreamWriter) hasMultilineSecretsLocked() bool {
	if s.hasShortMulti {
		return true
	}
	if s.tracker != nil && s.tracker.HasMultiline() {
		return true
	}
	if s.displayTracker != nil && s.displayTracker.HasMultiline() {
		return true
	}
	return false
}

func (s *StreamWriter) redactCompleteLocked(data string) string {
	return redactStringCombined(data, s.tracker, s.displayTracker, s.shortTokens, s.prevWordRune)
}

// Write buffers incoming bytes enough to detect secrets split across Write
// calls, scrubs complete matches, and forwards safe prefixes to the underlying
// writer. It always returns len(p) on success to satisfy io.Writer.
func (s *StreamWriter) Write(p []byte) (int, error) {
	origLen := len(p)
	if origLen == 0 {
		return 0, nil
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if !s.hasActiveSecretsLocked() {
		if len(s.buf) > 0 {
			if err := s.writeBytesLocked(s.buf); err != nil {
				return 0, err
			}
			s.buf = s.buf[:0]
		}
		if err := s.writeBytesLocked(p); err != nil {
			return 0, err
		}
		return origLen, nil
	}

	if s.emitMasks && s.tracker != nil {
		var err error
		s.atLineStart, err = s.tracker.emitGitHubActionsMasks(s.w, s.atLineStart)
		if err != nil {
			return 0, err
		}
	}

	s.buf = append(s.buf, p...)

	// Fast line-flush path: when no tracked secret contains a newline, any
	// bytes up to and including the last '\n' cannot span into future chunks.
	if !s.hasMultilineSecretsLocked() {
		if nl := bytes.LastIndexByte(s.buf, '\n'); nl >= 0 {
			complete := string(s.buf[:nl+1])
			scrubbed := s.redactCompleteLocked(complete)
			if err := s.writeStringLocked(scrubbed); err != nil {
				return 0, err
			}
			rest := copy(s.buf, s.buf[nl+1:])
			s.buf = s.buf[:rest]
		}
	}

	if err := s.drainSafePrefixLocked(); err != nil {
		return 0, err
	}

	return origLen, nil
}

// drainSafePrefixLocked scans s.buf up to len(s.buf)-holdback, where every
// candidate start index has enough lookahead so longest-first matching and
// short-token boundary checks never split or prematurely replace a secret.
func (s *StreamWriter) drainSafePrefixLocked() error {
	var trackerMax int
	if s.tracker != nil {
		s.tracker.mu.RLock()
		trackerMax = s.tracker.maxLen
	}
	var dispMax int
	if s.displayTracker != nil {
		s.displayTracker.mu.RLock()
		dispMax = s.displayTracker.maxLen
	}
	unlockTrackers := func() {
		if s.displayTracker != nil {
			s.displayTracker.mu.RUnlock()
		}
		if s.tracker != nil {
			s.tracker.mu.RUnlock()
		}
	}

	maxLen := max(trackerMax, dispMax)
	holdback := 0
	if maxLen > 0 {
		holdback = maxLen - 1
	}
	if len(s.shortTokens) > 0 {
		shortHoldback := s.maxShortLen + utf8.UTFMax
		if shortHoldback > holdback {
			holdback = shortHoldback
		}
	}
	if holdback <= 0 || len(s.buf) <= holdback {
		unlockTrackers()
		return nil
	}

	safeEnd := len(s.buf) - holdback
	bufStr := string(s.buf)

	var out bytes.Buffer
	cursor := 0
	for cursor < safeEnd {
		bestLen := 0
		if s.tracker != nil {
			if m := s.tracker.matchLongestAt(bufStr[cursor:]); m > bestLen {
				bestLen = m
			}
		}
		if s.displayTracker != nil {
			if m := s.displayTracker.matchLongestAt(bufStr[cursor:]); m > bestLen {
				bestLen = m
			}
		}
		if len(s.shortTokens) > 0 {
			if m := matchShortTokenAt(bufStr, cursor, s.shortTokens, s.prevWordRune); m > bestLen {
				bestLen = m
			}
		}
		if bestLen > 0 {
			out.WriteString(RedactedPlaceholder)
			cursor += bestLen
			continue
		}
		out.WriteByte(bufStr[cursor])
		cursor++
	}
	unlockTrackers()

	// Avoid splitting a multi-byte UTF-8 sequence when advancing by single bytes
	// without a match right at safeEnd.
	for cursor > 0 && cursor < len(s.buf) && !utf8.RuneStart(s.buf[cursor]) {
		// Only step back into literal bytes we just copied (never into a
		// replacement placeholder).
		if out.Len() == 0 {
			break
		}
		raw := out.Bytes()
		if bytes.HasSuffix(raw, []byte(RedactedPlaceholder)) {
			break
		}
		out.Truncate(len(raw) - 1)
		cursor--
	}

	if out.Len() > 0 {
		if err := s.writeBytesLocked(out.Bytes()); err != nil {
			return err
		}
	}
	if cursor > 0 {
		rest := copy(s.buf, s.buf[cursor:])
		s.buf = s.buf[:rest]
	}
	return nil
}

// Flush scrubs and writes any remaining held-back bytes to the underlying writer.
func (s *StreamWriter) Flush() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if len(s.buf) == 0 {
		return nil
	}
	data := string(s.buf)
	s.buf = s.buf[:0]
	data = s.redactCompleteLocked(data)
	return s.writeStringLocked(data)
}
