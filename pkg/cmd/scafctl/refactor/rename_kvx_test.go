// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package refactor

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	pkgrefactor "github.com/oakwood-commons/scafctl/pkg/refactor"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandRenameResolver_KvxOutputFlags(t *testing.T) {
	t.Parallel()

	t.Run("-o json dry-run emits structured envelope without mutating file", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t, cmdFixture)
		ioStreams, outBuf, errBuf := terminal.NewTestIOStreams()
		cliParams := testCliParams()
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, cliParams))

		cmd := CommandRenameResolver(cliParams, ioStreams, "scafctl/refactor/rename")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"environment", "env", "-f", path, "--dry-run", "-o", "json"})

		require.NoError(t, cmd.Execute())
		assert.Empty(t, errBuf.String())

		var got RenameOutput
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Equal(t, "resolver", got.Kind)
		assert.Equal(t, "environment", got.OldName)
		assert.Equal(t, "env", got.NewName)
		assert.True(t, got.DryRun)
		assert.GreaterOrEqual(t, got.Occurrences, 2)
		assert.Len(t, got.Edits, got.Occurrences)

		raw, err := os.ReadFile(path) //nolint:gosec // test fixture
		require.NoError(t, err)
		assert.Equal(t, cmdFixture, string(raw))
	})

	t.Run("-e expression emits bare scalar count", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t, cmdFixture)
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := testCliParams()
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, cliParams))

		cmd := CommandRenameResolver(cliParams, ioStreams, "scafctl/refactor/rename")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"environment", "env", "-f", path, "-e", "_.occurrences"})

		require.NoError(t, cmd.Execute())
		assert.Equal(t, "3", strings.TrimSpace(outBuf.String()))

		raw, err := os.ReadFile(path) //nolint:gosec // test fixture
		require.NoError(t, err)
		assert.Contains(t, string(raw), "env:")
	})

	t.Run("-o quiet suppresses stdout while applying rename", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t, cmdFixture)
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := testCliParams()
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, cliParams))

		cmd := CommandRenameResolver(cliParams, ioStreams, "scafctl/refactor/rename")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"environment", "env", "-f", path, "-o", "quiet"})

		require.NoError(t, cmd.Execute())
		assert.Empty(t, outBuf.String())

		raw, err := os.ReadFile(path) //nolint:gosec // test fixture
		require.NoError(t, err)
		assert.Contains(t, string(raw), "env:")
	})

	t.Run("invalid -o format fails with InvalidInput", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t, cmdFixture)
		ioStreams, _, _ := terminal.NewTestIOStreams()
		cliParams := testCliParams()
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, cliParams))

		cmd := CommandRenameResolver(cliParams, ioStreams, "scafctl/refactor/rename")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"environment", "env", "-f", path, "-o", "bogus"})

		err := cmd.Execute()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "invalid output format")

		directErr := runRename(ctx, &renameOptions{
			File:           path,
			CliParams:      cliParams,
			IOStreams:      ioStreams,
			KvxOutputFlags: flags.KvxOutputFlags{Output: "bogus"},
		}, "resolver", pkgrefactor.RenameResolver, "environment", "env")
		require.Error(t, directErr)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(directErr))
	})

	t.Run("-w filters edits and rejects invalid CEL", func(t *testing.T) {
		t.Parallel()
		path := writeFixture(t, cmdFixture)
		ioStreams, outBuf, _ := terminal.NewTestIOStreams()
		cliParams := testCliParams()
		ctx := writer.WithWriter(t.Context(), writer.New(ioStreams, cliParams))

		cmd := CommandRenameResolver(cliParams, ioStreams, "scafctl/refactor/rename")
		cmd.SetContext(ctx)
		cmd.SetArgs([]string{"environment", "env", "-f", path, "--dry-run", "-w", "_.line < 10", "-o", "json"})
		require.NoError(t, cmd.Execute())

		var got RenameOutput
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &got))
		assert.Len(t, got.Edits, 1)

		cmdBad := CommandRenameResolver(cliParams, ioStreams, "scafctl/refactor/rename")
		cmdBad.SetContext(ctx)
		cmdBad.SetArgs([]string{"environment", "env", "-f", path, "--dry-run", "-w", "_.bad("})
		err := cmdBad.Execute()
		require.Error(t, err)
		assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
	})
}
