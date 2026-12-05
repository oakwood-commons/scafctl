// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package cmdutil

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type failingTestWriter struct{}

func (failingTestWriter) Write([]byte) (int, error) {
	return 0, errors.New("broken pipe")
}

func TestShouldUseKvx(t *testing.T) {
	t.Parallel()

	assert.False(t, ShouldUseKvx(nil))
	assert.False(t, ShouldUseKvx(&kvx.OutputOptions{Format: kvx.OutputFormatAuto}))
	assert.False(t, ShouldUseKvx(&kvx.OutputOptions{}))

	assert.True(t, ShouldUseKvx(&kvx.OutputOptions{Format: kvx.OutputFormatJSON}))
	assert.True(t, ShouldUseKvx(&kvx.OutputOptions{Format: kvx.OutputFormatYAML}))
	assert.True(t, ShouldUseKvx(&kvx.OutputOptions{Format: kvx.OutputFormatTable}))
	assert.True(t, ShouldUseKvx(&kvx.OutputOptions{Format: kvx.OutputFormatQuiet}))
	assert.True(t, ShouldUseKvx(&kvx.OutputOptions{Format: kvx.OutputFormatAuto, Interactive: true}))
	assert.True(t, ShouldUseKvx(&kvx.OutputOptions{Format: kvx.OutputFormatAuto, Expression: "_.name"}))
	assert.True(t, ShouldUseKvx(&kvx.OutputOptions{Format: kvx.OutputFormatAuto, Where: "_.enabled"}))
}

func TestReplaceBinaryNameAndStripFormatFixedTokens(t *testing.T) {
	t.Parallel()

	src := "Fetches files into .scafctl/vendor/ for apiVersion: scafctl.io/v1 (scafctl.yaml, .scafctlignore).\nRun: scafctl lock update"
	got := ReplaceBinaryName(src, "mycli")
	assert.Contains(t, got, ".scafctl/vendor/")
	assert.Contains(t, got, "scafctl.io/v1")
	assert.Contains(t, got, "scafctl.yaml")
	assert.Contains(t, got, ".scafctlignore")
	assert.Contains(t, got, "mycli lock update")
	assert.NotContains(t, StripFormatFixedTokens(got), "scafctl")

	// Idempotent when binaryName itself contains "scafctl" (e.g. "myscafctl").
	once := ReplaceBinaryName("Run scafctl explain <kind>", "myscafctl")
	twice := ReplaceBinaryName(once, "myscafctl")
	assert.Equal(t, "Run myscafctl explain <kind>", once)
	assert.Equal(t, once, twice)

	// Substring binary names ("ctl", "scaf") still replace "scafctl" cleanly and idempotently.
	for _, subBin := range []string{"ctl", "scaf"} {
		subOnce := ReplaceBinaryName("Run scafctl lock update in .scafctl/vendor/", subBin)
		subTwice := ReplaceBinaryName(subOnce, subBin)
		assert.Equal(t, "Run "+subBin+" lock update in .scafctl/vendor/", subOnce)
		assert.Equal(t, subOnce, subTwice)
	}
}

func TestWriteKvxResult_QuietAndNil(t *testing.T) {
	t.Parallel()

	require.NoError(t, WriteKvxResult(nil, map[string]any{"a": 1}))

	ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
	opts := &kvx.OutputOptions{
		Format:    kvx.OutputFormatQuiet,
		IOStreams: ioStreams,
	}
	require.NoError(t, WriteKvxResult(opts, map[string]any{"a": 1}))
	assert.Empty(t, outBuf.String())
	assert.Empty(t, errBuf.String())
}

func TestWriteKvxResult_PlainScalarsAndExpressions(t *testing.T) {
	t.Parallel()

	type samplePayload struct {
		Name  string   `json:"name"`
		Count int      `json:"count"`
		OK    bool     `json:"ok"`
		Items []string `json:"items"`
	}

	payload := samplePayload{
		Name:  "demo",
		Count: 3,
		OK:    true,
		Items: []string{"alpha", "beta"},
	}

	t.Run("string scalar and integer comparison via expression", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		opts := &kvx.OutputOptions{
			Format:     kvx.OutputFormatAuto,
			Expression: "_.name",
			IOStreams:  ioStreams,
			Ctx:        context.Background(),
		}
		require.NoError(t, WriteKvxResult(opts, payload))
		assert.Equal(t, "demo\n", outBuf.String())

		outBuf.Reset()
		opts.Expression = "_.count == 3 && _.count > 0"
		require.NoError(t, WriteKvxResult(opts, payload))
		assert.Equal(t, "true\n", outBuf.String())
	})

	t.Run("scalar slice via expression and where-only filter emit bare lines", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		opts := &kvx.OutputOptions{
			Format:     kvx.OutputFormatAuto,
			Expression: "_.items",
			IOStreams:  ioStreams,
			Ctx:        context.Background(),
		}
		require.NoError(t, WriteKvxResult(opts, payload))
		assert.Equal(t, "alpha\nbeta\n", outBuf.String())

		outBuf.Reset()
		whereOnlyOpts := &kvx.OutputOptions{
			Format:    kvx.OutputFormatAuto,
			Where:     "_.startsWith('b')",
			IOStreams: ioStreams,
		}
		require.NoError(t, WriteKvxResult(whereOnlyOpts, []string{"alpha", "beta"}))
		assert.Equal(t, "beta\n", outBuf.String())
	})

	t.Run("where + expression pipeline", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		rows := []any{
			map[string]any{"name": "one", "enabled": true},
			map[string]any{"name": "two", "enabled": false},
			map[string]any{"name": "three", "enabled": true},
		}
		opts := &kvx.OutputOptions{
			Format:     kvx.OutputFormatAuto,
			Where:      "_.enabled",
			Expression: "_.map(x, x.name)",
			IOStreams:  ioStreams,
		}
		require.NoError(t, WriteKvxResult(opts, rows))
		assert.Equal(t, "one\nthree\n", outBuf.String())
	})

	t.Run("structured json format preserves JSON array on scalar slice", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		opts := &kvx.OutputOptions{
			Format:      kvx.OutputFormatJSON,
			Expression:  "_.items",
			PrettyPrint: true,
			IOStreams:   ioStreams,
		}
		require.NoError(t, WriteKvxResult(opts, payload))
		var got []string
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, []string{"alpha", "beta"}, got)
	})

	t.Run("explicit -o table on empty []any delegates to kvx instead of writing 0 bytes", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		opts := &kvx.OutputOptions{
			Format:    kvx.OutputFormatTable,
			IOStreams: ioStreams,
		}
		require.NoError(t, WriteKvxResult(opts, []any{}))
		assert.NotNil(t, outBuf)
	})

	t.Run("direct scalar and empty scalar slice without expression", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		opts := &kvx.OutputOptions{
			Format:    kvx.OutputFormatAuto,
			IOStreams: ioStreams,
		}
		require.NoError(t, WriteKvxResult(opts, 42))
		assert.Equal(t, "42\n", outBuf.String())

		outBuf.Reset()
		require.NoError(t, WriteKvxResult(opts, []string{}))
		assert.Empty(t, outBuf.String())
	})

	t.Run("non-scalar expression result delegates to kvx Write", func(t *testing.T) {
		t.Parallel()
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		opts := &kvx.OutputOptions{
			Format:     kvx.OutputFormatAuto,
			Expression: "{'n': _.name}",
			IOStreams:  ioStreams,
		}
		require.NoError(t, WriteKvxResult(opts, payload))
		assert.Contains(t, outBuf.String(), "demo")
	})

	t.Run("invalid expression surfaces error", func(t *testing.T) {
		t.Parallel()
		ioStreams, _, _ := terminal.NewTestIOStreams()
		opts := &kvx.OutputOptions{
			Format:     kvx.OutputFormatAuto,
			Expression: "_.does_not_compile(",
			IOStreams:  ioStreams,
		}
		err := WriteKvxResult(opts, payload)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "expression evaluation failed")
	})

	t.Run("underlying writer failure surfaces error", func(t *testing.T) {
		t.Parallel()
		ioStreams := terminal.NewIOStreams(nil, failingTestWriter{}, &bytes.Buffer{}, false)
		opts := &kvx.OutputOptions{
			Format:    kvx.OutputFormatJSON,
			IOStreams: ioStreams,
		}
		err := WriteKvxResult(opts, map[string]any{"ok": true})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "broken pipe")
	})
}
