// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package redact

import (
	"bytes"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type sampleWrappedError struct {
	err error
}

func (e *sampleWrappedError) Error() string { return e.err.Error() }
func (e *sampleWrappedError) Unwrap() error { return e.err }

func TestContainsDisallowedArgs_ScalarsJSONCSVQuotesAndTrackers(t *testing.T) {
	t.Parallel()

	scalars := NewScalarSet([]any{
		"xy",
		int(12345),
		map[string]any{"nestedShort": "zq", "nestedCode": 67890},
		[]int{4321},
		`a\t`,
		"ab/cd",
	})

	rejected := []struct {
		name         string
		inlineParams map[string]any
		rawTokens    []string
		literalNames []string
		testName     string
	}{
		{name: "quoted CSV", inlineParams: map[string]any{"tags": `"dev,xy"`}},
		{name: "single-quoted CSV", inlineParams: map[string]any{"tags": `'dev,xy'`}},
		{name: "CSV with second key=val", inlineParams: map[string]any{"list": "dev,other=xy"}},
		{name: "CSV with unmatched apostrophe", inlineParams: map[string]any{"list": "don't,xy"}},
		{name: "quote-wrapped JSON", inlineParams: map[string]any{"cfg": `"{\"pin\":12345}"`}},
		{name: "nested map short scalar", inlineParams: map[string]any{"token": "zq"}},
		{name: "typed int slice element", inlineParams: map[string]any{"code": "04321"}},
		{name: "quote-stripped double-quote literal", inlineParams: map[string]any{"pin": `"a\t"`}},
		{name: "quote-stripped single-quote literal", inlineParams: map[string]any{"pin": `'a\t'`}},
		{name: "JSON forward-slash escape scalar", inlineParams: map[string]any{"pin": `"ab\/cd"`}},
		{name: "merged repeated -r slice", inlineParams: map[string]any{"tags": []any{"dev", "xy"}}},
		{name: "action literal name", literalNames: []string{"xy"}},
		{name: "numeric test name", testName: "67890"},
	}

	for _, tc := range rejected {
		t.Run("rejects "+tc.name, func(t *testing.T) {
			t.Parallel()
			assert.True(t, ContainsDisallowedArgs(tc.inlineParams, tc.rawTokens, tc.literalNames, tc.testName, scalars))
		})
	}

	assert.False(t, ContainsDisallowedArgs(
		map[string]any{"env": "proxy", "count": "999"},
		[]string{"@params.yaml", "params.yaml", "pin", "@pin.txt", "pin.txt"},
		[]string{"deploy"},
		"clean-test",
		scalars,
	))
}

func TestContainsDisallowedArgs_JSONEscapedTrackedSecretWithEmptyScalarSet(t *testing.T) {
	t.Parallel()

	tr := NewTracker()
	tr.Track("credential-alpha-1234")
	empty := NewScalarSet()

	assert.True(t, ContainsDisallowedArgs(
		map[string]any{"cfg": `{"authorization":"Bearer cred\u0065ntial-alpha-1234"}`},
		nil, nil, "", empty, tr,
	))
	assert.True(t, ContainsDisallowedArgs(
		map[string]any{"auth": `"Bearer cred\u0065ntial-alpha-1234"`},
		nil, nil, "", empty, tr,
	))
	assert.True(t, ContainsDisallowedArgs(
		map[string]any{"cfg": `json://{"authorization":"Bearer cred\u0065ntial-alpha-1234"}`},
		nil, nil, "", empty, tr,
	))
	assert.False(t, ContainsDisallowedArgs(
		map[string]any{"env": "prod"},
		[]string{"@params.yaml", "params.yaml"},
		[]string{"deploy"},
		"clean-test",
		empty,
		tr,
	))
}

func TestMaskValues_AndDisplayError(t *testing.T) {
	t.Parallel()

	sensitive := []any{"xy", int(12345), int(123)}

	assert.Equal(t, RedactedPlaceholder, MaskValues("123.0", sensitive))
	assert.Equal(t, RedactedPlaceholder, MaskValues(
		map[string]any{"xy": "public", "12345": "public"},
		sensitive,
	))
	assert.Equal(t, RedactedPlaceholder, MaskValues(
		map[string]string{"xy": "public"},
		sensitive,
	))
	assert.Equal(t, []any{
		map[string]string{"safe": "ok"},
		RedactedPlaceholder,
	}, MaskValues(
		[]map[string]string{{"safe": "ok"}, {"12345": "public"}},
		sensitive,
	))
	assert.True(t, ValueEqual(map[string]any{"pin": float64(12345)}, map[string]any{"pin": int(12345)}))

	sentinel := errors.New("validation failed")
	wrapped := &sampleWrappedError{err: sentinel}
	errWithPin := errors.Join(wrapped, errors.New("invalid pin 12345"))
	scrubbed := DisplayError(errWithPin, []any{int(12345)}, nil)
	require.Error(t, scrubbed)
	assert.NotContains(t, scrubbed.Error(), "12345")
	assert.Contains(t, scrubbed.Error(), RedactedPlaceholder)
	assert.ErrorIs(t, scrubbed, sentinel)

	var target *sampleWrappedError
	assert.ErrorAs(t, scrubbed, &target)

	// Short string and short numeric secrets embedded in error text are scrubbed
	// at token boundaries without corrupting unrelated words.
	shortErr := DisplayError(errors.New("table rejected pin=42 and code=ab"), []any{int(42), "ab"}, nil)
	require.Error(t, shortErr)
	assert.Equal(t, "table rejected pin=[REDACTED] and code=[REDACTED]", shortErr.Error())

	// DisplayAny scrubs exact short/numeric values and token-bounded embedded short
	// values across structured outputs.
	gotAny := DisplayAny(map[string]any{
		"pin":    42,
		"code":   "ab",
		"stdout": "table pin=42 code=ab big=987654",
		"nested": []any{"val=42", int64(987654)},
	}, []any{int(42), "ab", int(987654)}, nil)
	assert.Equal(t, map[string]any{
		"pin":    RedactedPlaceholder,
		"code":   RedactedPlaceholder,
		"stdout": "table pin=[REDACTED] code=[REDACTED] big=[REDACTED]",
		"nested": []any{"val=[REDACTED]", RedactedPlaceholder},
	}, gotAny)
}

func TestStreamWriterWithValues_ShortAndNumericSecrets(t *testing.T) {
	t.Parallel()

	tracker := NewTracker()
	tracker.Track("long-secret-token")

	var buf bytes.Buffer
	sw := NewStreamWriterWithValues(&buf, tracker, []any{int(42), int(987654), "ab"})

	// Feed across awkward chunk boundaries to verify holdback + boundary matching.
	chunks := []string{
		"table pin=4",
		"2 code=a",
		"b id=987",
		"654 tok=long-sec",
		"ret-token\ntrail 42",
	}
	for _, chunk := range chunks {
		n, err := sw.Write([]byte(chunk))
		require.NoError(t, err)
		assert.Equal(t, len(chunk), n)
	}
	require.NoError(t, sw.Flush())

	got := buf.String()
	assert.Equal(t, "table pin=[REDACTED] code=[REDACTED] id=[REDACTED] tok=[REDACTED]\ntrail [REDACTED]", got)
	assert.NotContains(t, got, "42")
	assert.NotContains(t, got, "987654")
	assert.NotContains(t, got, "long-secret-token")
}

func TestDisplayAndStream_OverlappingSecretsAndMultilineShortSecret(t *testing.T) {
	t.Parallel()

	// Overlapping secret across ctxTracker ("9876") and sensitiveValues (987654):
	// single-pass longest-match must redact the full "987654" without leaking "54".
	ctxTracker := NewTracker()
	ctxTracker.Track("9876")

	assert.Equal(t, "id=[REDACTED]", DisplayAny("id=987654", []any{int(987654)}, ctxTracker))
	assert.Equal(t, map[string]any{"token=[REDACTED]": "ok"}, DisplayAny(map[string]any{"token=987654": "ok"}, []any{int(987654)}, ctxTracker))
	assert.Equal(t, map[string]string{"token=[REDACTED]": "ok"}, DisplayAny(map[string]string{"token=987654": "ok"}, []any{int(987654)}, ctxTracker))

	// Typed maps and slices (such as []int, map[string]int, map[int]string) must
	// be normalized and redacted instead of falling through unchanged.
	typedOut := DisplayAny(map[string]any{
		"pins":   []int{42, 7},
		"nested": map[string]int{"secret": 42, "keep": 7},
		"keyed":  map[int]string{7: "id=987654"},
	}, []any{int(42), int(987654)}, ctxTracker)
	assert.Equal(t, map[string]any{
		"pins":   []any{RedactedPlaceholder, 7},
		"nested": map[string]any{"secret": RedactedPlaceholder, "keep": 7},
		"keyed":  map[string]any{"7": "id=[REDACTED]"},
	}, typedOut)
	errOut := DisplayError(errors.New("id=987654"), []any{int(987654)}, ctxTracker)
	require.Error(t, errOut)
	assert.Equal(t, "id=[REDACTED]", errOut.Error())

	var overlapBuf bytes.Buffer
	overlapSW := NewStreamWriterWithValues(&overlapBuf, ctxTracker, []any{int(987654)})
	_, err := overlapSW.Write([]byte("id=987654\n"))
	require.NoError(t, err)
	require.NoError(t, overlapSW.Flush())
	assert.Equal(t, "id=[REDACTED]\n", overlapBuf.String())

	// Multiline short secret ("a\nb") split across two newline-terminated writes
	// must not be released by the line-flush fast path.
	var multiBuf bytes.Buffer
	multiSW := NewStreamWriterWithValues(&multiBuf, nil, []any{"a\nb"})
	_, err = multiSW.Write([]byte("secret=a\n"))
	require.NoError(t, err)
	_, err = multiSW.Write([]byte("b\n"))
	require.NoError(t, err)
	require.NoError(t, multiSW.Flush())
	assert.Equal(t, "secret=[REDACTED]\n", multiBuf.String())
}
