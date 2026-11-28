// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package render

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCommandRender_StructureAndFlags(t *testing.T) {
	t.Parallel()

	cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
	ioStreams, _, _ := terminal.NewTestIOStreams()

	cmd := CommandRender(cliParams, ioStreams, "mycli")
	require.NotNil(t, cmd)
	assert.Equal(t, "render [name[@version]]", cmd.Use)
	assert.Equal(t, []string{"rn"}, cmd.Aliases)
	assert.NotNil(t, cmd.RunE, "render should execute solution rendering directly")
	assert.NotNil(t, cmd.PreRun, "render should track changed flags via PreRun")
	assert.NotNil(t, cmd.Args, "render should validate positional arg count")
	assert.Contains(t, cmd.Long, "mycli render")

	// Every flag on 'render solution' must also be registered on local Flags() of 'render',
	// and never on PersistentFlags() (which would collide with the child subcommand).
	solCmd := CommandSolution(cliParams, ioStreams, "mycli/render")
	solCmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
		parentFlag := cmd.LocalNonPersistentFlags().Lookup(f.Name)
		require.NotNilf(t, parentFlag, "render local Flags() missing --%s", f.Name)
		assert.Equal(t, f.Shorthand, parentFlag.Shorthand)
		assert.Nilf(t, cmd.PersistentFlags().Lookup(f.Name), "render PersistentFlags() must not bind --%s", f.Name)
	})
}

func TestCommandRender_DirectExecutionAndSubcommandParity(t *testing.T) {
	t.Parallel()

	const effectiveSol = `apiVersion: scafctl.io/v1
kind: Solution
metadata:
  name: direct-render-demo
  version: 1.0.0
spec:
  resolvers:
    env:
      type: string
      resolve:
        with:
          - provider: static
            inputs:
              value: prod
`

	t.Run("direct render --effective -f file matches render solution", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		solFile := filepath.Join(dir, "solution.yaml")
		require.NoError(t, os.WriteFile(solFile, []byte(effectiveSol), 0o600))

		cliParams1 := &settings.Run{NoColor: true, BinaryName: "scafctl"}
		io1, out1, _ := terminal.NewTestIOStreams()
		cmd1 := CommandRender(cliParams1, io1, "scafctl")
		cmd1.SetArgs([]string{"--effective", "-f", solFile, "-o", "yaml"})
		cmd1.SetContext(writer.WithWriter(context.Background(), writer.New(io1, cliParams1)))
		require.NoError(t, cmd1.Execute())

		cliParams2 := &settings.Run{NoColor: true, BinaryName: "scafctl"}
		io2, out2, _ := terminal.NewTestIOStreams()
		cmd2 := CommandRender(cliParams2, io2, "scafctl")
		cmd2.SetArgs([]string{"solution", "--effective", "-f", solFile, "-o", "yaml"})
		cmd2.SetContext(writer.WithWriter(context.Background(), writer.New(io2, cliParams2)))
		require.NoError(t, cmd2.Execute())

		assert.Contains(t, out1.String(), "direct-render-demo")
		assert.Equal(t, out2.String(), out1.String())
	})

	t.Run("bare render auto-discovers solution in working directory", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "solution.yaml"), []byte(effectiveSol), 0o600))

		cliParams := &settings.Run{NoColor: true, BinaryName: "scafctl"}
		ioStreams, out, _ := terminal.NewTestIOStreams()
		cmd := CommandRender(cliParams, ioStreams, "scafctl")
		cmd.SetArgs([]string{"--effective"})
		ctx := provider.WithWorkingDirectory(context.Background(), dir)
		ctx = writer.WithWriter(ctx, writer.New(ioStreams, cliParams))
		cmd.SetContext(ctx)

		require.NoError(t, cmd.Execute())
		assert.Contains(t, out.String(), "direct-render-demo")
	})

	t.Run("direct render rejects local file positional arg and catalog ref in -f with embedder hint", func(t *testing.T) {
		t.Parallel()
		cliParams := &settings.Run{NoColor: true, BinaryName: "mycli"}
		ioStreams, _, _ := terminal.NewTestIOStreams()

		cmd1 := CommandRender(cliParams, ioStreams, "mycli")
		cmd1.SetArgs([]string{"./solution.yaml"})
		err1 := cmd1.Execute()
		require.Error(t, err1)
		assert.Contains(t, err1.Error(), "mycli render -f ./solution.yaml")

		cmd2 := CommandRender(cliParams, ioStreams, "mycli")
		cmd2.SetArgs([]string{"-f", "my-app"})
		err2 := cmd2.Execute()
		require.Error(t, err2)
		assert.Contains(t, err2.Error(), "mycli render my-app")
	})
}

func BenchmarkCommandRender(b *testing.B) {
	cliParams := settings.NewCliParams()
	ioStreams, _, _ := terminal.NewTestIOStreams()
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		CommandRender(cliParams, ioStreams, "scafctl")
	}
}
