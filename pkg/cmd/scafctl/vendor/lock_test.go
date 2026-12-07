// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package vendor

import (
	"bytes"
	"strings"
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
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

func TestLockSchema_DetailCardAndSnapshot(t *testing.T) {
	_, ds, err := tui.ParseSchemaWithDisplay(lockSchemaJSON)
	require.NoError(t, err)
	require.NotNil(t, ds)
	require.NotNil(t, ds.Detail)

	result := bundler.VendorUpdateResult{
		UpdateCount: 2,
		DryRun:      true,
		Entries: []bundler.UpdateEntry{
			{
				Ref:           "deploy-k8s@^1.0.0",
				Constraint:    "^1.0.0",
				Status:        bundler.UpdateStatusUpdated,
				LockedVersion: "1.0.0",
				LatestVersion: "1.2.0",
				NeedsUpdate:   true,
			},
		},
		PluginEntries: []bundler.PluginUpdateEntry{
			{
				Name:          "exec",
				Kind:          "provider",
				Status:        bundler.UpdateStatusUpdated,
				LockedVersion: "0.7.0",
				LatestVersion: "0.7.1",
				ResolvedFrom:  "official",
				NeedsUpdate:   true,
			},
		},
	}

	payload := buildLockCardPayload(result)
	for _, width := range []int{80, 120} {
		var out bytes.Buffer
		require.NoError(t, kvx.View(payload,
			kvx.WithIO(strings.NewReader(""), &out),
			kvx.WithNoColor(true),
			kvx.WithDimensions(width, 24),
			kvx.WithDisplaySchemaJSON(lockSchemaJSON),
			kvx.WithColumnHints(lockColumnHints()),
		))
		got := out.String()
		assert.Contains(t, got, "Lock Update", "width=%d", width)
		assert.Contains(t, got, "Dependencies", "width=%d", width)
		assert.Contains(t, got, "deploy-k8s", "width=%d", width)
		assert.Contains(t, got, "Plugins", "width=%d", width)
		assert.Contains(t, got, "exec", "width=%d", width)
	}

	for _, dims := range [][2]int{{60, 20}, {80, 24}, {120, 30}} {
		snap, err := kvx.Snapshot(payload,
			kvx.WithNoColor(true),
			kvx.WithDimensions(dims[0], dims[1]),
			kvx.WithDisplaySchemaJSON(lockSchemaJSON),
			kvx.WithColumnHints(lockColumnHints()),
			kvx.WithAppName("mycli lock update"),
		)
		require.NoError(t, err, "dims=%dx%d", dims[0], dims[1])
		assert.Contains(t, snap, "mycli lock update", "dims=%dx%d", dims[0], dims[1])
		assert.Contains(t, snap, "Summary", "dims=%dx%d", dims[0], dims[1])
		assert.Contains(t, snap, "Updates", "dims=%dx%d", dims[0], dims[1])
		assert.Contains(t, snap, "Dependencies", "dims=%dx%d", dims[0], dims[1])
		assert.Contains(t, snap, "Plugins", "dims=%dx%d", dims[0], dims[1])
	}

	t.Run("emitVendorUpdateReport routes explicit auto to detail card and preserves raw result for json/where/table", func(t *testing.T) {
		resultWithDigest := result
		resultWithDigest.Entries = []bundler.UpdateEntry{
			{
				Ref:           "deploy-k8s@^1.0.0",
				Constraint:    "^1.0.0",
				Status:        bundler.UpdateStatusUpdated,
				LockedVersion: "1.0.0",
				LatestVersion: "1.2.0",
				LockedDigest:  "sha256:aaaa",
				LatestDigest:  "sha256:bbbb",
				NeedsUpdate:   true,
			},
		}

		// Explicit -o auto renders the x-kvx-detail card.
		ioAuto, outAuto, _ := terminal.NewTestIOStreams()
		cliAuto := settings.NewCliParams()
		cliAuto.NoColor = true
		wAuto := writer.New(ioAuto, cliAuto)
		optsAuto := &UpdateOptions{
			CliParams:      cliAuto,
			IOStreams:      ioAuto,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "auto", FormatExplicit: true},
		}
		require.NoError(t, emitVendorUpdateReport(t.Context(), optsAuto, wAuto, resultWithDigest))
		assert.Contains(t, outAuto.String(), "Lock Update")
		assert.Contains(t, outAuto.String(), "Dependencies")
		assert.Contains(t, outAuto.String(), "deploy-k8s")

		// Default (FormatExplicit == false) does not write duplicate kvx output.
		ioDef, outDef, _ := terminal.NewTestIOStreams()
		wDef := writer.New(ioDef, cliAuto)
		optsDef := &UpdateOptions{
			CliParams:      cliAuto,
			IOStreams:      ioDef,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "auto", FormatExplicit: false},
		}
		require.NoError(t, emitVendorUpdateReport(t.Context(), optsDef, wDef, resultWithDigest))
		assert.Empty(t, outDef.String())

		// -w filter preserves full VendorUpdateResult fields (lockedDigest/latestDigest/needsUpdate).
		ioWhere, outWhere, _ := terminal.NewTestIOStreams()
		wWhere := writer.New(ioWhere, cliAuto)
		optsWhere := &UpdateOptions{
			CliParams:      cliAuto,
			IOStreams:      ioWhere,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "json", FormatExplicit: true, Where: "_.needsUpdate == true"},
		}
		require.NoError(t, emitVendorUpdateReport(t.Context(), optsWhere, wWhere, resultWithDigest))
		assert.Contains(t, outWhere.String(), "sha256:bbbb")
		assert.Contains(t, outWhere.String(), `"needsUpdate": true`)
	})
}
