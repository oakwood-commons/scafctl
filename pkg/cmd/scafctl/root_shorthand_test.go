// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestRoot_NoShorthandConflicts walks the entire command tree constructed by
// Root(nil) and forces Cobra to merge persistent flags into every subcommand.
// If any ancestor persistent flag shares a single-letter shorthand with a
// descendant local or persistent flag, pflag panics during merge.
func TestRoot_NoShorthandConflicts(t *testing.T) {
	t.Parallel()

	rootCmd, cleanup := Root(nil)
	defer cleanup()
	require.NotNil(t, rootCmd)

	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		require.NotPanics(t, func() {
			inherited := cmd.InheritedFlags()
			local := cmd.LocalNonPersistentFlags()
			local.VisitAll(func(f *pflag.Flag) {
				if f.Shorthand == "" {
					return
				}
				conflict := inherited.ShorthandLookup(f.Shorthand)
				assert.Nilf(t, conflict,
					"command %q local flag --%s (-%s) collides with inherited flag --%s",
					cmd.CommandPath(), f.Name, f.Shorthand, flagName(conflict))
			})
			_ = cmd.Flags()
		}, "shorthand conflict on %q", cmd.CommandPath())

		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}

	walk(rootCmd)
}

func flagName(f *pflag.Flag) string {
	if f == nil {
		return ""
	}
	return f.Name
}

func TestRoot_DebugShorthandCapitalD(t *testing.T) {
	t.Parallel()

	t.Run("root binds -D to --debug and leaves -d unbound", func(t *testing.T) {
		t.Parallel()
		rootCmd, cleanup := Root(nil)
		defer cleanup()

		dUpper := rootCmd.PersistentFlags().ShorthandLookup("D")
		require.NotNil(t, dUpper, "expected -D shorthand on root persistent flags")
		assert.Equal(t, "debug", dUpper.Name)

		assert.Nil(t, rootCmd.PersistentFlags().ShorthandLookup("d"),
			"root persistent flags must not bind -d so subcommands can use -d for --description/--data")
	})

	t.Run("-D enables debug log level at runtime", func(t *testing.T) {
		t.Parallel()
		emptyCfg := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(emptyCfg, []byte("{}\n"), 0o600))

		ioStreams, _, _ := terminal.NewTestIOStreams()
		var gotParams *settings.Run
		cmd, cleanup := Root(&RootOptions{
			IOStreams:  ioStreams,
			ConfigPath: emptyCfg,
			PreRunHook: func(c *cobra.Command, _ []string) error {
				gotParams, _ = settings.FromContext(c.Context())
				return nil
			},
		})
		defer cleanup()

		cmd.SetArgs([]string{"-D", "version", "-o", "json"})
		require.NoError(t, cmd.Execute())
		require.NotNil(t, gotParams)
		assert.Equal(t, "debug", gotParams.MinLogLevel)
	})

	t.Run("subcommands with local -d execute through Root without conflict", func(t *testing.T) {
		t.Parallel()
		emptyCfg := filepath.Join(t.TempDir(), "config.yaml")
		require.NoError(t, os.WriteFile(emptyCfg, []byte("{}\n"), 0o600))

		for _, args := range [][]string{
			{"new", "solution", "demo-app", "-d", "Demo description"},
			{"eval", "cel", "--expression", "int(_.x) + 1", "-d", `{"x": 41}`},
			{"eval", "template", "-t", "{{ .env }}", "-d", `{"env": "prod"}`},
		} {
			ioStreams, stdout, _ := terminal.NewTestIOStreams()
			cmd, cleanup := Root(&RootOptions{
				IOStreams:  ioStreams,
				ConfigPath: emptyCfg,
			})
			cmd.SetArgs(args)
			err := cmd.Execute()
			cleanup()
			require.NoErrorf(t, err, "args %v should succeed", args)
			assert.NotEmpty(t, stdout.String())
		}
	})
}

// reservedShorthandViolations walks root and all descendant commands, inspecting
// both local Flags() and PersistentFlags() to enforce global shorthand invariants:
//   - -f is reserved exclusively for --file
//   - -o is reserved exclusively for --output format selection (never a file path)
func reservedShorthandViolations(root *cobra.Command) []string {
	var violations []string

	checkFlagSet := func(cmdPath, setKind string, fs *pflag.FlagSet) {
		fs.VisitAll(func(f *pflag.Flag) {
			switch f.Shorthand {
			case "f":
				if f.Name != "file" {
					violations = append(violations, fmt.Sprintf(
						"command %q %s flag --%s binds reserved shorthand -f (reserved exclusively for --file)",
						cmdPath, setKind, f.Name,
					))
				}
			case "o":
				if f.Name != "output" {
					violations = append(violations, fmt.Sprintf(
						"command %q %s flag --%s binds reserved shorthand -o (reserved exclusively for --output format)",
						cmdPath, setKind, f.Name,
					))
					return
				}
				usageLower := strings.ToLower(f.Usage)
				isFormatDesc := strings.Contains(usageLower, "format") || strings.Contains(usageLower, "json")
				isFilePathDesc := strings.Contains(usageLower, "path") || strings.Contains(usageLower, "file")
				if !isFormatDesc || isFilePathDesc {
					violations = append(violations, fmt.Sprintf(
						"command %q %s flag --%s (-o) usage %q must describe an output format selector, not a file path (use --output-file without -o)",
						cmdPath, setKind, f.Name, f.Usage,
					))
				}
			}
		})
	}

	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		checkFlagSet(cmd.CommandPath(), "local", cmd.LocalNonPersistentFlags())
		checkFlagSet(cmd.CommandPath(), "persistent", cmd.PersistentFlags())
		_ = cmd.Flags()
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}

	walk(root)
	return violations
}

func TestRoot_ReservedShorthands(t *testing.T) {
	t.Parallel()

	t.Run("all commands reserve -f for --file and -o for --output format", func(t *testing.T) {
		t.Parallel()
		rootCmd, cleanup := Root(nil)
		defer cleanup()
		require.NotNil(t, rootCmd)

		violations := reservedShorthandViolations(rootCmd)
		assert.Empty(t, violations, "reserved shorthand violations:\n%s", strings.Join(violations, "\n"))
	})

	t.Run("detects -f and -o misuse on local and persistent flags", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name    string
			setup   func(root *cobra.Command)
			wantSub string
		}{
			{
				name: "local --force claiming -f",
				setup: func(root *cobra.Command) {
					sub := &cobra.Command{Use: "bad-force"}
					sub.Flags().BoolP("force", "f", false, "Skip confirmation")
					root.AddCommand(sub)
				},
				wantSub: `flag --force binds reserved shorthand -f`,
			},
			{
				name: "persistent --force-refresh claiming -f",
				setup: func(root *cobra.Command) {
					sub := &cobra.Command{Use: "bad-persist"}
					sub.PersistentFlags().BoolP("force-refresh", "f", false, "Force refresh")
					root.AddCommand(sub)
				},
				wantSub: `persistent flag --force-refresh binds reserved shorthand -f`,
			},
			{
				name: "local --output-file claiming -o",
				setup: func(root *cobra.Command) {
					sub := &cobra.Command{Use: "bad-outfile"}
					sub.Flags().StringP("output-file", "o", "", "Destination path")
					root.AddCommand(sub)
				},
				wantSub: `flag --output-file binds reserved shorthand -o`,
			},
			{
				name: "local --output with file path usage claiming -o",
				setup: func(root *cobra.Command) {
					sub := &cobra.Command{Use: "bad-save"}
					sub.Flags().StringP("output", "o", "", "Output file path (required)")
					root.AddCommand(sub)
				},
				wantSub: `must describe an output format selector, not a file path`,
			},
			{
				name: "local --output mentioning json and file destination claiming -o",
				setup: func(root *cobra.Command) {
					sub := &cobra.Command{Use: "bad-json-file"}
					sub.Flags().StringP("output", "o", "", "Write JSON output to file")
					root.AddCommand(sub)
				},
				wantSub: `must describe an output format selector, not a file path`,
			},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				root := &cobra.Command{Use: "scafctl"}
				tt.setup(root)
				violations := reservedShorthandViolations(root)
				require.Len(t, violations, 1)
				assert.Contains(t, violations[0], tt.wantSub)
			})
		}
	})
}

func TestRoot_NoInputFlagAndEnv(t *testing.T) {
	emptyCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(emptyCfg, []byte("{}\n"), 0o600))

	t.Run("--no-input flag sets cliParams.NoInput", func(t *testing.T) {
		ioStreams, _, _ := terminal.NewTestIOStreams()
		var gotParams *settings.Run
		cmd, cleanup := Root(&RootOptions{
			IOStreams:  ioStreams,
			ConfigPath: emptyCfg,
			PreRunHook: func(c *cobra.Command, _ []string) error {
				gotParams, _ = settings.FromContext(c.Context())
				return nil
			},
		})
		defer cleanup()

		cmd.SetArgs([]string{"--no-input", "version", "-o", "json"})
		require.NoError(t, cmd.Execute())
		require.NotNil(t, gotParams)
		assert.True(t, gotParams.NoInput)
	})

	t.Run("embedder env prefix MYCLI_NO_INPUT sets cliParams.NoInput", func(t *testing.T) {
		t.Setenv("MYCLI_NO_INPUT", "1")
		ioStreams, _, _ := terminal.NewTestIOStreams()
		var gotParams *settings.Run
		cmd, cleanup := Root(&RootOptions{
			BinaryName: "mycli",
			IOStreams:  ioStreams,
			ConfigPath: emptyCfg,
			PreRunHook: func(c *cobra.Command, _ []string) error {
				gotParams, _ = settings.FromContext(c.Context())
				return nil
			},
		})
		defer cleanup()

		cmd.SetArgs([]string{"version", "-o", "json"})
		require.NoError(t, cmd.Execute())
		require.NotNil(t, gotParams)
		assert.True(t, gotParams.NoInput)
	})

	t.Run("RootOptions.NoInput seeds default", func(t *testing.T) {
		ioStreams, _, _ := terminal.NewTestIOStreams()
		var gotParams *settings.Run
		cmd, cleanup := Root(&RootOptions{
			IOStreams:  ioStreams,
			ConfigPath: emptyCfg,
			NoInput:    true,
			PreRunHook: func(c *cobra.Command, _ []string) error {
				gotParams, _ = settings.FromContext(c.Context())
				return nil
			},
		})
		defer cleanup()

		cmd.SetArgs([]string{"version", "-o", "json"})
		require.NoError(t, cmd.Execute())
		require.NotNil(t, gotParams)
		assert.True(t, gotParams.NoInput)
	})
}
