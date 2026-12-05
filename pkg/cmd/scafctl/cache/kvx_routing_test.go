// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"bytes"
	"context"
	"os"
	"testing"

	cachelib "github.com/oakwood-commons/scafctl/pkg/cache"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRunClear_HonorsExpressionCSVAndTree(t *testing.T) {
	t.Parallel()

	execClear := func(t *testing.T, f flags.KvxOutputFlags) string {
		t.Helper()
		var stdout, stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

		opts := &ClearOptions{
			CliParams:      cliParams,
			IOStreams:      ioStreams,
			Yes:            true,
			KvxOutputFlags: f,
			clearFn: func(_ cachelib.Kind, _, _ string) (cachelib.ClearOutput, error) {
				return cachelib.ClearOutput{
					RemovedFiles: 3,
					RemovedBytes: 2048,
					RemovedHuman: "2.0 KB",
				}, nil
			},
		}
		kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
			kvx.WithIOStreams(ioStreams),
			kvx.WithOutputContext(ctx),
			kvx.WithOutputNoColor(true),
			kvx.WithOutputAppName("mycli cache clear"),
		)
		require.NoError(t, runClear(ctx, opts, kvxOpts))
		return stdout.String()
	}

	assert.Equal(t, "3\n", execClear(t, flags.KvxOutputFlags{Output: "auto", Expression: "_.removedFiles"}))
	assert.Contains(t, execClear(t, flags.KvxOutputFlags{Output: "csv", FormatExplicit: true}), "removedFiles")
	assert.Contains(t, execClear(t, flags.KvxOutputFlags{Output: "tree", FormatExplicit: true}), "2.0 KB")
	assert.Contains(t, execClear(t, flags.KvxOutputFlags{Output: "auto"}), "Cleared cache")

	t.Run("preflight rejects non-TTY interactive and -o test before clearing cache", func(t *testing.T) {
		t.Parallel()
		for _, f := range []flags.KvxOutputFlags{
			{Interactive: true},
			{Output: "test", FormatExplicit: true},
		} {
			var stdout, stderr bytes.Buffer
			ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
			cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
			ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
			cleared := false
			opts := &ClearOptions{
				CliParams:      cliParams,
				IOStreams:      ioStreams,
				Yes:            true,
				KvxOutputFlags: f,
				clearFn: func(_ cachelib.Kind, _, _ string) (cachelib.ClearOutput, error) {
					cleared = true
					return cachelib.ClearOutput{}, nil
				},
			}
			kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags, kvx.WithIOStreams(ioStreams))
			err := runClear(ctx, opts, kvxOpts)
			require.Error(t, err)
			assert.False(t, cleared, "clearFn must not run when output preflight fails")
		}

		devNull, openErr := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
		require.NoError(t, openErr)
		defer func() { _ = devNull.Close() }()

		var stderr bytes.Buffer
		ioStreams := terminal.NewIOStreams(nil, devNull, &stderr, false)
		cliParams := &settings.Run{BinaryName: "mycli", NoColor: true}
		ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))
		cleared := false
		opts := &ClearOptions{
			CliParams:      cliParams,
			IOStreams:      ioStreams,
			Yes:            true,
			KvxOutputFlags: flags.KvxOutputFlags{Interactive: true},
			clearFn: func(_ cachelib.Kind, _, _ string) (cachelib.ClearOutput, error) {
				cleared = true
				return cachelib.ClearOutput{}, nil
			},
		}
		kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags, kvx.WithIOStreams(ioStreams))
		err := runClear(ctx, opts, kvxOpts)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "interactive mode requires a terminal")
		assert.False(t, cleared, "clearFn must not run when stdout is redirected to os.DevNull with -i")
	})
}
