// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package input

import (
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestInput_NoInputFlagBlocksPrompts(t *testing.T) {
	t.Parallel()

	ioStreams, _, _ := terminal.NewTestIOStreams()
	cliParams := settings.NewCliParams()
	cliParams.NoInput = true

	in := NewWithTestResponses(ioStreams, cliParams, "yes", "secret", "line")

	// SkipCondition (--yes) still succeeds under --no-input.
	ok, err := in.Confirm(NewConfirmOptions().WithSkipCondition(true).WithDefault(true))
	require.NoError(t, err)
	assert.True(t, ok)

	_, err = in.Confirm(NewConfirmOptions().WithPrompt("Proceed?"))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--no-input")

	_, err = in.ReadPassword(NewPasswordOptions().WithPrompt("Password: "))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--no-input")

	_, err = in.ReadLine(NewLineOptions().WithPrompt("Name: "))
	require.Error(t, err)
	assert.Contains(t, err.Error(), "--no-input")
}

func TestInput_NonInteractiveOutputFormatBlocksPrompts(t *testing.T) {
	t.Parallel()

	for _, format := range []string{"json", "yaml", "quiet", "text", "tree", "test", "csv", "toml", "raw"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			ioStreams, _, _ := terminal.NewTestIOStreams()
			cliParams := settings.NewCliParams()

			in := NewWithTestResponses(ioStreams, cliParams, "yes", "secret", "line").WithOutputFormat(format)

			_, err := in.Confirm(NewConfirmOptions().WithPrompt("Proceed?"))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "non-interactive")

			_, err = in.ReadPassword(NewPasswordOptions().WithPrompt("Password: "))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "non-interactive")

			_, err = in.ReadLine(NewLineOptions().WithPrompt("Name: "))
			require.Error(t, err)
			assert.Contains(t, err.Error(), "non-interactive")
		})
	}
}
