// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package input

import (
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// NewTestInput creates an Input instance for testing with pre-configured responses.
func NewTestInput(responses ...string) *Input {
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()

	return &Input{
		ioStreams:     ioStreams,
		cliParams:     cliParams,
		testMode:      true,
		testResponses: responses,
		testIndex:     0,
	}
}

func TestConfirm_YesResponse(t *testing.T) {
	input := NewTestInput("yes")
	opts := NewConfirmOptions().WithPrompt("Delete file?")
	confirmed, err := input.Confirm(opts)
	require.NoError(t, err)
	assert.True(t, confirmed)
}

func TestConfirm_NoResponse(t *testing.T) {
	input := NewTestInput("no")
	opts := NewConfirmOptions().WithPrompt("Delete file?")
	confirmed, err := input.Confirm(opts)
	require.NoError(t, err)
	assert.False(t, confirmed)
}

func TestConfirm_EmptyUsesDefault(t *testing.T) {
	tests := []struct {
		name     string
		response string
		defVal   bool
		expected bool
	}{
		{"empty with default true", "", true, true},
		{"empty with default false", "", false, false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := NewTestInput(tt.response)
			opts := NewConfirmOptions().WithPrompt("Continue?").WithDefault(tt.defVal)
			confirmed, err := input.Confirm(opts)
			require.NoError(t, err)
			assert.Equal(t, tt.expected, confirmed)
		})
	}
}

func TestConfirm_QuietModeDoesNotAutoConfirm(t *testing.T) {
	t.Run("prompts interactively in test mode even when quiet is set", func(t *testing.T) {
		in := NewTestInput("no")
		in.cliParams.IsQuiet = true
		opts := NewConfirmOptions().WithPrompt("Delete secret?").WithDefault(true)
		confirmed, err := in.Confirm(opts)
		require.NoError(t, err)
		assert.False(t, confirmed, "--quiet must never auto-confirm or return default without reading input")
	})

	t.Run("fails on non-TTY stdin with actionable --yes hint even when quiet is set", func(t *testing.T) {
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := settings.NewCliParams()
		cliParams.IsQuiet = true
		in := New(ioStreams, cliParams)
		confirmed, err := in.Confirm(NewConfirmOptions().WithPrompt("Delete secret?").WithDefault(true))
		require.Error(t, err)
		assert.False(t, confirmed)
		assert.EqualError(t, err, "cannot prompt for confirmation: stdin is not a terminal (pass --yes (-y) to confirm)")
		assert.Empty(t, outBuf.String())
	})
}

func TestConfirm_SkipCondition(t *testing.T) {
	input := NewTestInput()
	opts := NewConfirmOptions().WithDefault(false).WithSkipCondition(true)
	confirmed, err := input.Confirm(opts)
	require.NoError(t, err)
	assert.False(t, confirmed)
}

func TestReadPassword_Simple(t *testing.T) {
	input := NewTestInput("mypassword")
	opts := NewPasswordOptions().WithPrompt("Enter password: ")
	password, err := input.ReadPassword(opts)
	require.NoError(t, err)
	assert.Equal(t, "mypassword", password)
}

func TestReadPassword_WithConfirmation(t *testing.T) {
	t.Run("matching passwords", func(t *testing.T) {
		input := NewTestInput("mypassword", "mypassword")
		opts := NewPasswordOptions().WithConfirmation(true)
		password, err := input.ReadPassword(opts)
		require.NoError(t, err)
		assert.Equal(t, "mypassword", password)
	})

	t.Run("non-matching passwords", func(t *testing.T) {
		input := NewTestInput("password1", "password2")
		opts := NewPasswordOptions().WithConfirmation(true)
		_, err := input.ReadPassword(opts)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "passwords do not match")
	})
}

func TestReadPassword_MinLength(t *testing.T) {
	t.Run("meets minimum", func(t *testing.T) {
		input := NewTestInput("password123")
		opts := NewPasswordOptions().WithMinLength(8)
		password, err := input.ReadPassword(opts)
		require.NoError(t, err)
		assert.Equal(t, "password123", password)
	})

	t.Run("below minimum", func(t *testing.T) {
		input := NewTestInput("pass")
		opts := NewPasswordOptions().WithMinLength(8)
		_, err := input.ReadPassword(opts)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "must be at least 8 characters")
	})
}

func TestReadLine_Simple(t *testing.T) {
	input := NewTestInput("hello world")
	opts := NewLineOptions().WithPrompt("Enter value: ")
	line, err := input.ReadLine(opts)
	require.NoError(t, err)
	assert.Equal(t, "hello world", line)
}

func TestReadLine_WithDefault(t *testing.T) {
	t.Run("empty input uses default", func(t *testing.T) {
		input := NewTestInput("")
		opts := NewLineOptions().WithPrompt("Enter name: ").WithDefault("John")
		line, err := input.ReadLine(opts)
		require.NoError(t, err)
		assert.Equal(t, "John", line)
	})
}

func TestContext(t *testing.T) {
	t.Run("WithInput and FromContext", func(t *testing.T) {
		input := NewTestInput()
		ctx := WithInput(context.Background(), input)
		retrieved := FromContext(ctx)
		assert.NotNil(t, retrieved)
		assert.Equal(t, input, retrieved)
	})

	t.Run("FromContext with no Input returns nil", func(t *testing.T) {
		retrieved := FromContext(context.Background())
		assert.Nil(t, retrieved)
	})
}

func TestNew(t *testing.T) {
	ioStreams := &terminal.IOStreams{
		In:     io.NopCloser(bytes.NewReader([]byte{})),
		Out:    &bytes.Buffer{},
		ErrOut: &bytes.Buffer{},
	}
	cliParams := settings.NewCliParams()
	input := New(ioStreams, cliParams)
	assert.NotNil(t, input)
	assert.Equal(t, ioStreams, input.ioStreams)
	assert.Equal(t, cliParams, input.cliParams)
	assert.False(t, input.testMode)
}

func TestPasswordOptions_WithConfirmPrompt(t *testing.T) {
	opts := NewPasswordOptions()
	opts.WithConfirmPrompt("confirm: ")
	assert.Equal(t, "confirm: ", opts.ConfirmPrompt)
}

func TestPasswordOptions_WithAllowEmpty(t *testing.T) {
	opts := NewPasswordOptions()
	opts.WithAllowEmpty(true)
	assert.True(t, opts.AllowEmpty)
}

func TestLineOptions_WithAllowEmpty(t *testing.T) {
	opts := NewLineOptions()
	opts.WithAllowEmpty(false)
	assert.False(t, opts.AllowEmpty)
}

func TestLineOptions_WithValidator(t *testing.T) {
	opts := NewLineOptions()
	validator := func(s string) error { return nil }
	opts.WithValidator(validator)
	assert.NotNil(t, opts.Validator)
}

func TestPromptsWriteToStderrOnly(t *testing.T) {
	t.Run("Confirm writes prompt to ErrOut and leaves Out empty", func(t *testing.T) {
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		in := &Input{
			ioStreams:     ioStreams,
			cliParams:     settings.NewCliParams(),
			testMode:      true,
			testResponses: []string{"yes"},
		}
		confirmed, err := in.Confirm(NewConfirmOptions().WithPrompt("Proceed with update?"))
		require.NoError(t, err)
		assert.True(t, confirmed)
		assert.Empty(t, outBuf.String(), "stdout must stay clean for structured output")
		assert.Contains(t, errBuf.String(), "Proceed with update? (y/N): ")
	})

	t.Run("ReadLine writes prompt to ErrOut and leaves Out empty", func(t *testing.T) {
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		in := &Input{
			ioStreams:     ioStreams,
			cliParams:     settings.NewCliParams(),
			testMode:      true,
			testResponses: []string{"custom-val"},
		}
		got, err := in.ReadLine(NewLineOptions().WithPrompt("Value: "))
		require.NoError(t, err)
		assert.Equal(t, "custom-val", got)
		assert.Empty(t, outBuf.String(), "stdout must stay clean for structured output")
		assert.Contains(t, errBuf.String(), "Value: ")
	})
}

func TestInput_CancellationUnblocksPrompts(t *testing.T) {
	t.Parallel()

	t.Run("Confirm unblocks when context is canceled during interactive read", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		in := New(ioStreams, settings.NewCliParams())
		in.interactiveReader = func(rCtx context.Context, _ io.Reader, _ io.Writer) (string, error) {
			cancel()
			<-rCtx.Done()
			return "", rCtx.Err()
		}
		ctx = WithInput(ctx, in)

		confirmed, err := FromContext(ctx).Confirm(NewConfirmOptions().WithPrompt("Delete?"))
		require.ErrorIs(t, err, context.Canceled)
		assert.False(t, confirmed)
		assert.Empty(t, outBuf.String())
		assert.Contains(t, errBuf.String(), "Delete? (y/N): \n")
	})

	t.Run("ReadPassword unblocks without echoing when context is canceled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		in := New(ioStreams, settings.NewCliParams()).WithContext(ctx)
		in.interactiveReader = func(rCtx context.Context, _ io.Reader, echo io.Writer) (string, error) {
			assert.Equal(t, io.Discard, echo, "password reads must discard echo")
			cancel()
			<-rCtx.Done()
			return "", rCtx.Err()
		}

		pw, err := in.ReadPassword(NewPasswordOptions().WithPrompt("Password: "))
		require.ErrorIs(t, err, context.Canceled)
		assert.Empty(t, pw)
		assert.Empty(t, outBuf.String())
		assert.Equal(t, "Password: \n", errBuf.String())
	})

	t.Run("ReadLine unblocks when context is already canceled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		in := NewTestInput("ignored").WithContext(ctx)
		_, err := in.ReadLine(NewLineOptions())
		require.ErrorIs(t, err, context.Canceled)
	})
}
