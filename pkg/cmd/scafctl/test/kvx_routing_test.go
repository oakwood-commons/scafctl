// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package test

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShouldShowTestProgress_SuppressesInteractiveAndTree(t *testing.T) {
	t.Parallel()

	assert.True(t, shouldShowTestProgress(&FunctionalOptions{
		KvxOutputFlags: flags.KvxOutputFlags{Output: "auto"},
	}))
	assert.False(t, shouldShowTestProgress(&FunctionalOptions{
		KvxOutputFlags: flags.KvxOutputFlags{Output: "auto", Interactive: true},
	}), "interactive TUI mode must suppress live per-test progress lines")
	assert.False(t, shouldShowTestProgress(&FunctionalOptions{
		KvxOutputFlags: flags.KvxOutputFlags{Output: "tree"},
	}), "tree output must suppress live per-test progress lines")
}

func TestRunFunctional_PreflightPreventsSnapshotOverwriteOnNonTTYInteractive(t *testing.T) {
	t.Parallel()

	const originalGolden = "golden-before-preflight\n"
	const solYAML = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: snapshot-preflight-test
  version: 1.0.0
spec:
  resolvers:
    greeting:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: overwritten
  testing:
    config:
      skipBuiltins: true
    cases:
      snap-case:
        description: Snapshot test case
        command: [run, resolver]
        snapshot: testdata/snapshots/greeting.txt
`

	for _, tc := range []struct {
		name  string
		flags flags.KvxOutputFlags
		want  string
	}{
		{
			name:  "non-TTY interactive",
			flags: flags.KvxOutputFlags{Output: "auto", Interactive: true},
			want:  "interactive mode requires a terminal",
		},
		{
			name:  "unsupported test format",
			flags: flags.KvxOutputFlags{Output: "test", FormatExplicit: true},
			want:  `output format "test" is not supported`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			dir := t.TempDir()
			solPath := filepath.Join(dir, "solution.yaml")
			snapDir := filepath.Join(dir, "testdata", "snapshots")
			require.NoError(t, os.MkdirAll(snapDir, 0o755))
			snapPath := filepath.Join(snapDir, "greeting.txt")
			require.NoError(t, os.WriteFile(snapPath, []byte(originalGolden), 0o600))
			require.NoError(t, os.WriteFile(solPath, []byte(solYAML), 0o600))

			var stdout, stderr bytes.Buffer
			ioStreams := terminal.NewIOStreams(nil, &stdout, &stderr, false)
			cliParams := settings.NewCliParams()
			ctx := writer.WithWriter(context.Background(), writer.New(ioStreams, cliParams))

			opts := &FunctionalOptions{
				IOStreams:       ioStreams,
				CliParams:       cliParams,
				File:            solPath,
				UpdateSnapshots: true,
				KvxOutputFlags:  tc.flags,
			}

			err := runFunctional(ctx, opts)
			require.Error(t, err)
			assert.Equal(t, exitcode.InvalidInput, exitcode.GetCode(err))
			assert.Contains(t, err.Error(), tc.want)

			gotGolden, readErr := os.ReadFile(snapPath)
			require.NoError(t, readErr)
			assert.Equal(t, originalGolden, string(gotGolden), "golden snapshot must remain untouched when output preflight fails")
		})
	}
}
