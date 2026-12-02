// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package redact

import (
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
}
