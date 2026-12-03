// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package vendor

import (
	"bytes"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandLock(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	cmd := CommandLock(cliParams, ioStreams, "scafctl")
	require.NotNil(t, cmd)
	assert.Equal(t, "lock", cmd.Use)
	assert.Equal(t, "Manage solution lockfile and pinned dependencies", cmd.Short)
	assert.False(t, cmd.Hidden)
	assert.Empty(t, cmd.Deprecated)
	assert.True(t, cmd.SilenceUsage)
	assert.NotNil(t, cmd.RunE, "parent lock command needs a help-only RunE so NoArgs rejects unknown subcommands")

	subCmds := cmd.Commands()
	require.Len(t, subCmds, 1, "should have 1 subcommand: update")
	assert.Equal(t, "update", subCmds[0].Name())
}

func TestCommandLock_BareShowsHelpAndUnknownErrors(t *testing.T) {
	t.Parallel()
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()

	bare := CommandLock(cliParams, ioStreams, "scafctl")
	bare.SetArgs([]string{})
	bare.SilenceErrors = true
	bare.SilenceUsage = true
	assert.NoError(t, bare.Execute())

	unknown := CommandLock(cliParams, ioStreams, "scafctl")
	unknown.SetArgs([]string{"bogus-subcommand"})
	unknown.SilenceErrors = true
	unknown.SilenceUsage = true
	err := unknown.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "unknown command")
}

func TestCommandVendor_HiddenAndDeprecatedEmbedderBinaryName(t *testing.T) {
	t.Parallel()

	defaultCmd := CommandVendor(settings.NewCliParams(), nil, "scafctl")
	assert.True(t, defaultCmd.Hidden)
	assert.Empty(t, defaultCmd.Deprecated)
	assert.Equal(t, "use 'scafctl lock' instead", defaultCmd.Annotations[cmdinfo.DeprecationAnnotationKey])

	embedderParams := settings.NewCliParams()
	embedderParams.BinaryName = "mycli"
	ioStreams, stdout, stderr := terminal.NewTestIOStreams()
	embedderCmd := CommandVendor(embedderParams, ioStreams, "mycli")
	assert.True(t, embedderCmd.Hidden)
	assert.Empty(t, embedderCmd.Deprecated)
	assert.Equal(t, "use 'mycli lock' instead", embedderCmd.Annotations[cmdinfo.DeprecationAnnotationKey])
	assert.NotContains(t, embedderCmd.Annotations[cmdinfo.DeprecationAnnotationKey], "scafctl")

	embedderCmd.SetOut(stdout)
	embedderCmd.SetArgs([]string{})
	require.NoError(t, embedderCmd.Execute())
	assert.Contains(t, stdout.String(), "update")
	assert.NotContains(t, stdout.String(), "is deprecated")
	assert.Contains(t, stderr.String(), `Command "vendor" is deprecated, use 'mycli lock' instead`)
	assert.NotContains(t, stderr.String(), "scafctl")

	var nilStdout, nilStderr bytes.Buffer
	nilStreamCmd := CommandVendor(embedderParams, nil, "mycli")
	nilStreamCmd.SetOut(&nilStdout)
	nilStreamCmd.SetErr(&nilStderr)
	nilStreamCmd.SetArgs([]string{})
	require.NoError(t, nilStreamCmd.Execute())
	assert.NotContains(t, nilStdout.String(), "is deprecated")
	assert.Contains(t, nilStderr.String(), `Command "vendor" is deprecated, use 'mycli lock' instead`)
}

func BenchmarkCommandLock(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandLock(cliParams, ioStreams, "scafctl")
	}
}
