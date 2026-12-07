// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package scafctl

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/update"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// reservedShorthands maps globally reserved single-letter flag shorthands to
// their canonical long flag name across the entire CLI command tree.
var reservedShorthands = map[string]string{
	"f": "file",
	"o": "output",
	"i": "interactive",
	"e": "expression",
	"w": "where",
	"c": "catalog",
	"k": "kind",
	"y": "yes",
}

// nonKvxOutputAllowlist locks the exact set of commands permitted to register a
// local --output flag outside pkg/cmd/flags.KvxOutputFlags. Every entry maps a
// root-relative command path to its justification; adding a new non-kvx
// --output command fails TestRootContract_OutputFlagStandardization, and
// migrating an allowlisted command to KvxOutputFlags forces removing its entry.
//
// Note: "render" and "render solution" share registerSolutionFlags because bare
// "render" defaults to "render solution".
var nonKvxOutputAllowlist = map[string]string{
	"secrets get":     "prints raw secret bytes by default with --no-newline (raw|text|json|yaml|quiet)",
	"secrets export":  "file-only export format selector (yaml|json) paired with required --output-file",
	"get openapi":     "Huma OpenAPI specification exporter (json|yaml) with --output-file",
	"serve openapi":   "hidden deprecated alias forwarding to 'get openapi'",
	"render":          "default-subcommand entrypoint sharing 'render solution' flags (json|yaml|test|graph)",
	"render solution": "action-graph/effective/snapshot renderer with bespoke json|yaml|test|graph modes",
	"eval refs":       "lightweight resolver-reference extractor supporting text|json|yaml",
}

// relativeCommandPath returns cmd's path stripped of its root command name
// (e.g. "scafctl secrets get" -> "secrets get").
func relativeCommandPath(cmd *cobra.Command) string {
	full := cmd.CommandPath()
	rootName := cmd.Root().Name()
	if full == rootName {
		return ""
	}
	return strings.TrimPrefix(full, rootName+" ")
}

// contractReservedShorthandViolations walks root and all descendant commands
// (including hidden ones) and enforces reservedShorthands on both local and
// persistent flags, including the rule that -o/--output describes an output
// format selector rather than a file path.
func contractReservedShorthandViolations(root *cobra.Command) []string {
	var violations []string

	checkFlagSet := func(cmdPath, setKind string, fs *pflag.FlagSet) {
		fs.VisitAll(func(f *pflag.Flag) {
			expectedName, reserved := reservedShorthands[f.Shorthand]
			if !reserved {
				return
			}
			if f.Name != expectedName {
				violations = append(violations, fmt.Sprintf(
					"command %q %s flag --%s binds reserved shorthand -%s (reserved exclusively for --%s)",
					cmdPath, setKind, f.Name, f.Shorthand, expectedName,
				))
				return
			}
			if f.Shorthand == "o" {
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
		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}

	walk(root)
	return violations
}

// isKvxBackedOutput reports whether cmd's local --output flag was registered
// via pkg/cmd/flags.KvxOutputFlags struct helpers, verified via the
// KvxOutputFlagAnnotation flag marker and chained PreRunE validator without
// invoking command PreRunE hooks.
func isKvxBackedOutput(cmd *cobra.Command, outFlag *pflag.Flag) bool {
	if cmd == nil || outFlag == nil || cmd.PreRunE == nil {
		return false
	}
	vals, ok := outFlag.Annotations[flags.KvxOutputFlagAnnotation]
	if !ok || len(vals) == 0 || vals[0] != "true" {
		return false
	}
	return strings.HasPrefix(outFlag.Usage, "Output format:")
}

// outputFlagContractViolations walks root and checks every command registering
// a local or persistent --output flag against the KvxOutputFlags contract and
// allowlist.
func outputFlagContractViolations(root *cobra.Command, allowlist map[string]string) []string {
	var violations []string
	seenAllowlisted := make(map[string]bool, len(allowlist))

	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if persistOut := cmd.PersistentFlags().Lookup("output"); persistOut != nil {
			violations = append(violations, fmt.Sprintf(
				"command %q registers --output as a persistent flag; --output must be registered locally via flags.KvxOutputFlags",
				cmd.CommandPath(),
			))
		}

		outFlag := cmd.LocalNonPersistentFlags().Lookup("output")
		if outFlag != nil {
			relPath := relativeCommandPath(cmd)
			if outFlag.Shorthand != "o" {
				violations = append(violations, fmt.Sprintf(
					"command %q registers --output without required -o shorthand (got %q)",
					cmd.CommandPath(), outFlag.Shorthand,
				))
			}

			kvxBacked := isKvxBackedOutput(cmd, outFlag)
			_, allowed := allowlist[relPath]
			switch {
			case !kvxBacked && !allowed:
				violations = append(violations, fmt.Sprintf(
					"command %q registers --output outside flags.KvxOutputFlags and is not in nonKvxOutputAllowlist",
					cmd.CommandPath(),
				))
			case kvxBacked && allowed:
				violations = append(violations, fmt.Sprintf(
					"command %q now uses flags.KvxOutputFlags; remove stale entry %q from nonKvxOutputAllowlist",
					cmd.CommandPath(), relPath,
				))
			case !kvxBacked && allowed:
				seenAllowlisted[relPath] = true
			}
		}

		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}

	walk(root)

	stale := make([]string, 0)
	for path := range allowlist {
		if !seenAllowlisted[path] {
			stale = append(stale, path)
		}
	}
	sort.Strings(stale)
	for _, path := range stale {
		violations = append(violations, fmt.Sprintf(
			"nonKvxOutputAllowlist entry %q was not matched by any non-kvx --output command in the live tree",
			path,
		))
	}

	return violations
}

// fmtErrorPattern matches Go fmt formatting error markers such as "%!(EXTRA",
// "%!s(MISSING)", "%!d(string=...)", "%!,(string=...)", or "%!\n(MISSING)".
var fmtErrorPattern = regexp.MustCompile(`(?s)%!.?\(`)

// formatErrorViolations walks root and all descendant commands (including hidden
// ones) checking for Go fmt verb error markers in command metadata and flag
// usage text.
func formatErrorViolations(root *cobra.Command) []string {
	var violations []string

	check := func(cmdPath, field, text string) {
		if match := fmtErrorPattern.FindString(text); match != "" {
			violations = append(violations, fmt.Sprintf(
				"command %q %s contains Go fmt formatting error marker %q",
				cmdPath, field, match,
			))
		}
	}

	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		cmdPath := cmd.CommandPath()
		check(cmdPath, "Use", cmd.Use)
		check(cmdPath, "Short", cmd.Short)
		check(cmdPath, "Long", cmd.Long)
		check(cmdPath, "Example", cmd.Example)

		cmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
			check(cmdPath, "flag --"+f.Name+" usage", f.Usage)
		})
		cmd.PersistentFlags().VisitAll(func(f *pflag.Flag) {
			check(cmdPath, "persistent flag --"+f.Name+" usage", f.Usage)
		})

		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}

	walk(root)
	return violations
}

func TestRootContract_ReservedShorthands(t *testing.T) {
	t.Parallel()

	t.Run("live command tree honors all reserved shorthands", func(t *testing.T) {
		t.Parallel()

		rootCmd, cleanup := Root(nil)
		defer cleanup()
		require.NotNil(t, rootCmd)

		violations := contractReservedShorthandViolations(rootCmd)
		assert.Empty(t, violations, "reserved shorthand violations:\n%s", strings.Join(violations, "\n"))
	})

	t.Run("detects rebinding of each reserved shorthand", func(t *testing.T) {
		t.Parallel()

		tests := []struct {
			name      string
			flagName  string
			shorthand string
			usage     string
			wantSub   string
		}{
			{name: "-f bound to --force", flagName: "force", shorthand: "f", usage: "Force operation", wantSub: "reserved exclusively for --file"},
			{name: "-o bound to --output-file", flagName: "output-file", shorthand: "o", usage: "Output path", wantSub: "reserved exclusively for --output"},
			{name: "-o with file path usage", flagName: "output", shorthand: "o", usage: "Write output to file path", wantSub: "not a file path"},
			{name: "-i bound to --input", flagName: "input", shorthand: "i", usage: "Input archive", wantSub: "reserved exclusively for --interactive"},
			{name: "-e bound to --env", flagName: "env", shorthand: "e", usage: "Target environment", wantSub: "reserved exclusively for --expression"},
			{name: "-w bound to --watch", flagName: "watch", shorthand: "w", usage: "Watch for updates", wantSub: "reserved exclusively for --where"},
			{name: "-c bound to --config", flagName: "config", shorthand: "c", usage: "Config path", wantSub: "reserved exclusively for --catalog"},
			{name: "-k bound to --key", flagName: "key", shorthand: "k", usage: "Secret key", wantSub: "reserved exclusively for --kind"},
			{name: "-y bound to --yaml", flagName: "yaml", shorthand: "y", usage: "Emit YAML", wantSub: "reserved exclusively for --yes"},
		}

		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				root := &cobra.Command{Use: "embedtest"}
				sub := &cobra.Command{Use: "bad"}
				sub.Flags().StringP(tt.flagName, tt.shorthand, "", tt.usage)
				root.AddCommand(sub)

				violations := contractReservedShorthandViolations(root)
				require.Len(t, violations, 1)
				assert.Contains(t, violations[0], tt.wantSub)
			})
		}
	})
}

func TestRootContract_OutputFlagStandardization(t *testing.T) {
	t.Parallel()

	t.Run("every --output command embeds KvxOutputFlags or is in locked allowlist", func(t *testing.T) {
		t.Parallel()

		rootCmd, cleanup := Root(nil)
		defer cleanup()
		require.NotNil(t, rootCmd)

		for path, justification := range nonKvxOutputAllowlist {
			assert.NotEmpty(t, strings.TrimSpace(justification),
				"allowlist entry %q must include a clear justification", path)
		}

		violations := outputFlagContractViolations(rootCmd, nonKvxOutputAllowlist)
		assert.Empty(t, violations, "output flag standardization violations:\n%s", strings.Join(violations, "\n"))
	})

	t.Run("detects unallowlisted custom --output command", func(t *testing.T) {
		t.Parallel()

		root := &cobra.Command{Use: "embedtest"}
		sub := &cobra.Command{Use: "rogue"}
		sub.Flags().StringP("output", "o", "json", "Output format: json, yaml")
		root.AddCommand(sub)

		violations := outputFlagContractViolations(root, map[string]string{})
		require.Len(t, violations, 1)
		assert.Contains(t, violations[0], "outside flags.KvxOutputFlags")
	})

	t.Run("rejects custom --output even when PreRunE validates format", func(t *testing.T) {
		t.Parallel()

		var rawFormat string
		root := &cobra.Command{Use: "embedtest"}
		sub := &cobra.Command{
			Use: "rogue-validated",
			PreRunE: func(_ *cobra.Command, _ []string) error {
				return flags.ValidateKvxOutputFormat(rawFormat)
			},
		}
		sub.Flags().StringVarP(&rawFormat, "output", "o", "auto", "Output format: auto, json, yaml")
		root.AddCommand(sub)

		violations := outputFlagContractViolations(root, map[string]string{})
		require.Len(t, violations, 1)
		assert.Contains(t, violations[0], "outside flags.KvxOutputFlags")
	})

	t.Run("detects persistent --output flag", func(t *testing.T) {
		t.Parallel()

		root := &cobra.Command{Use: "embedtest"}
		sub := &cobra.Command{Use: "rogue-persist"}
		sub.PersistentFlags().StringP("output", "o", "json", "Output format: json, yaml")
		root.AddCommand(sub)

		violations := outputFlagContractViolations(root, map[string]string{})
		require.Len(t, violations, 1)
		assert.Contains(t, violations[0], "persistent flag")
	})

	t.Run("detects stale allowlist entry", func(t *testing.T) {
		t.Parallel()

		root := &cobra.Command{Use: "embedtest"}
		violations := outputFlagContractViolations(root, map[string]string{
			"retired cmd": "no longer exists",
		})
		require.Len(t, violations, 1)
		assert.Contains(t, violations[0], "was not matched")
	})
}

// contractBinaryNameLeakViolations walks root and all descendant commands
// (including hidden and deprecated shims, skipping only Cobra's built-in help
// and completion commands) checking Use, Short, Long, Example, and local/
// persistent flag usage strings for hardcoded default binary name leaks.
func contractBinaryNameLeakViolations(root *cobra.Command, binaryName string) []string {
	var violations []string

	checkField := func(cmdPath, fieldName, value string) {
		lower := strings.ToLower(cmdutil.StripFormatFixedTokens(value))
		if binaryName != "" && !strings.EqualFold(binaryName, settings.CliBinaryName) {
			lowerBin := strings.ToLower(binaryName)
			if strings.Contains(lowerBin, settings.CliBinaryName) {
				if doubled := strings.ReplaceAll(lowerBin, settings.CliBinaryName, lowerBin); doubled != lowerBin && strings.Contains(lower, doubled) {
					violations = append(violations, fmt.Sprintf(
						"command %q %s contains doubled binary name %q",
						cmdPath, fieldName, doubled,
					))
				}
				lower = strings.ReplaceAll(lower, lowerBin, "")
			}
			if envPrefix := strings.ToLower(settings.SafeEnvPrefix(binaryName)); strings.Contains(envPrefix, settings.CliBinaryName) {
				lower = strings.ReplaceAll(lower, envPrefix, "")
			}
		}
		if strings.Contains(lower, settings.CliBinaryName) {
			violations = append(violations, fmt.Sprintf(
				"command %q %s contains literal %q",
				cmdPath, fieldName, settings.CliBinaryName,
			))
		}
	}

	var walk func(cmd *cobra.Command)
	walk = func(cmd *cobra.Command) {
		if cmd.HasParent() && (cmd.Name() == "help" || cmd.Name() == "completion") {
			return
		}

		cmdPath := cmd.CommandPath()
		checkField(cmdPath, "Use", cmd.Use)
		checkField(cmdPath, "Short", cmd.Short)
		checkField(cmdPath, "Long", cmd.Long)
		checkField(cmdPath, "Example", cmd.Example)

		cmd.LocalNonPersistentFlags().VisitAll(func(f *pflag.Flag) {
			checkField(cmdPath, "local flag --"+f.Name+" usage", f.Usage)
		})
		cmd.PersistentFlags().VisitAll(func(f *pflag.Flag) {
			checkField(cmdPath, "persistent flag --"+f.Name+" usage", f.Usage)
		})

		for _, sub := range cmd.Commands() {
			walk(sub)
		}
	}

	walk(root)
	return violations
}

func TestRootContract_EmbeddabilityAndHelpQuality(t *testing.T) {
	origApp := paths.AppName()
	t.Cleanup(func() {
		paths.SetAppName(origApp)
	})

	const embedBin = "embedtest"
	rootCmd, cleanup := Root(&RootOptions{
		BinaryName: embedBin,
		UpdateConfig: &update.Config{
			Backend: &stubUpdateBackend{latest: "1.0.0"},
		},
	})
	defer cleanup()
	require.NotNil(t, rootCmd)
	assert.Equal(t, embedBin, rootCmd.Use)
	require.NotNil(t, findChildCommand(rootCmd, "update"), "embeddability scan must include the update command")

	t.Run("no hardcoded scafctl leaks across full command tree", func(t *testing.T) {
		violations := contractBinaryNameLeakViolations(rootCmd, embedBin)
		assert.Empty(t, violations, "literal %q leaks found for BinaryName=%q:\n%s",
			settings.CliBinaryName, embedBin, strings.Join(violations, "\n"))
	})

	t.Run("binary name leak detector covers hidden and deprecated shims", func(t *testing.T) {
		root := &cobra.Command{Use: embedBin}
		hidden := &cobra.Command{
			Use:    "legacy",
			Short:  "Run scafctl legacy shim",
			Hidden: true,
		}
		hidden.Flags().String("cfg", "", "Path to scafctl config")
		root.AddCommand(hidden)

		violations := contractBinaryNameLeakViolations(root, embedBin)
		assert.Len(t, violations, 2)
		joined := strings.Join(violations, "\n")
		assert.Contains(t, joined, "Short")
		assert.Contains(t, joined, "local flag --cfg usage")
	})

	t.Run("every command has non-empty Use and Short", func(t *testing.T) {
		var missing []string
		var walk func(cmd *cobra.Command)
		walk = func(cmd *cobra.Command) {
			if cmd.HasParent() && (cmd.Name() == "help" || cmd.Name() == "completion") {
				return
			}
			if strings.TrimSpace(cmd.Use) == "" {
				missing = append(missing, fmt.Sprintf("command %q has empty Use", cmd.CommandPath()))
			}
			if strings.TrimSpace(cmd.Short) == "" {
				missing = append(missing, fmt.Sprintf("command %q has empty Short", cmd.CommandPath()))
			}
			for _, sub := range cmd.Commands() {
				walk(sub)
			}
		}
		walk(rootCmd)
		assert.Empty(t, missing, "commands missing metadata:\n%s", strings.Join(missing, "\n"))
	})

	t.Run("zero fmt formatting error markers across full tree", func(t *testing.T) {
		violations := formatErrorViolations(rootCmd)
		assert.Empty(t, violations, "Go fmt error markers found:\n%s", strings.Join(violations, "\n"))
	})

	t.Run("formatErrorViolations detects fmt error markers", func(t *testing.T) {
		root := &cobra.Command{Use: "embedtest"}
		sub := &cobra.Command{
			Use:     "broken",
			Short:   "Broken %!s(MISSING)",
			Long:    "Bad verb 100%!,(string=example)",
			Example: "embedtest broken %!(EXTRA string=oops)",
		}
		sub.Flags().String("foo", "", "bad flag %!d(string=bar)")
		newlineSub := &cobra.Command{
			Use:   "multiline",
			Short: "Line break %!\n(MISSING)",
		}
		root.AddCommand(sub, newlineSub)

		violations := formatErrorViolations(root)
		assert.Len(t, violations, 5)
		joined := strings.Join(violations, "\n")
		assert.Contains(t, joined, "Short")
		assert.Contains(t, joined, "Long")
		assert.Contains(t, joined, "Example")
		assert.Contains(t, joined, "flag --foo usage")
		assert.Contains(t, joined, "multiline")
	})
}

func TestRootContract_SubtreeMounting(t *testing.T) {
	origApp := paths.AppName()
	t.Cleanup(func() {
		paths.SetAppName(origApp)
	})

	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("XDG_DATA_HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")

	emptyCfg := filepath.Join(t.TempDir(), "config.yaml")
	require.NoError(t, os.WriteFile(emptyCfg, []byte("telemetry:\n  enabled: false\n"), 0o600))

	newMountedTree := func(t *testing.T, hook func(*cobra.Command, []string) error) (*cobra.Command, *bytes.Buffer, *bytes.Buffer, func()) {
		t.Helper()
		var outBuf, errBuf bytes.Buffer
		streams := terminal.NewIOStreams(io.NopCloser(bytes.NewReader(nil)), &outBuf, &errBuf, false)

		cli, cleanup := Root(&RootOptions{
			IOStreams:                   streams,
			BinaryName:                  "acme",
			Use:                         "platform",
			ConfigPath:                  emptyCfg,
			DisableOfficialCatalog:      true,
			DisableEmbeddedAuthDefaults: true,
			DisableOfficialProviders:    true,
			DisableOfficialAuthHandlers: true,
			PreRunHook:                  hook,
			ExitFunc:                    func(int) {},
		})

		parent := &cobra.Command{
			Use:   "acme",
			Short: "Acme enterprise CLI",
		}
		parent.AddCommand(cli)
		parent.SetOut(&outBuf)
		parent.SetErr(&errBuf)
		return parent, &outBuf, &errBuf, cleanup
	}

	t.Run("mounted subtree renders help without scafctl leaks", func(t *testing.T) {
		parent, outBuf, _, cleanup := newMountedTree(t, nil)
		defer cleanup()

		parent.SetArgs([]string{"platform", "--help"})
		require.NoError(t, parent.Execute())

		help := outBuf.String()
		assert.Contains(t, help, "acme platform [command]")
		assert.Contains(t, help, `Use "acme platform options"`)
		assert.NotContains(t, strings.ToLower(cmdutil.StripFormatFixedTokens(help)), settings.CliBinaryName)
	})

	t.Run("mounted subtree subcommand help preserves parent command path", func(t *testing.T) {
		parent, outBuf, _, cleanup := newMountedTree(t, nil)
		defer cleanup()

		parent.SetArgs([]string{"platform", "run", "--help"})
		require.NoError(t, parent.Execute())

		help := outBuf.String()
		assert.Contains(t, help, "acme platform run [command]")
		assert.Contains(t, help, `Use "acme platform options"`)
	})

	t.Run("mounted subtree options command lists inherited persistent flags", func(t *testing.T) {
		parent, outBuf, _, cleanup := newMountedTree(t, nil)
		defer cleanup()

		parent.SetArgs([]string{"platform", "options"})
		require.NoError(t, parent.Execute())

		out := outBuf.String()
		assert.Contains(t, out, "--no-color")
		assert.Contains(t, out, "--no-input")
		assert.Contains(t, out, "--quiet")
		assert.Contains(t, out, "--debug")
	})

	t.Run("mounted subtree executes subcommand with persistent flags and command prefix", func(t *testing.T) {
		var gotParams *settings.Run
		parent, outBuf, errBuf, cleanup := newMountedTree(t, func(c *cobra.Command, _ []string) error {
			gotParams, _ = settings.FromContext(c.Context())
			return nil
		})
		defer cleanup()

		parent.SetArgs([]string{"platform", "--no-color", "--no-input", "-D", "version", "-o", "json"})
		require.NoError(t, parent.Execute())

		require.NotNil(t, gotParams)
		assert.Equal(t, "acme", gotParams.BinaryName)
		assert.Equal(t, []string{"platform"}, gotParams.CommandPrefix)
		assert.True(t, gotParams.NoColor)
		assert.True(t, gotParams.NoInput)
		assert.Equal(t, "debug", gotParams.MinLogLevel)

		var payload map[string]any
		require.NoError(t, json.Unmarshal(outBuf.Bytes(), &payload),
			"expected valid JSON on stdout, got stdout=%q stderr=%q", outBuf.String(), errBuf.String())
	})
}

func TestRootContract_RootCredentialHelpers(t *testing.T) {
	t.Parallel()

	rootCmd, cleanup := Root(nil)
	defer cleanup()
	require.NotNil(t, rootCmd)

	directChildren := make(map[string]*cobra.Command)
	for _, sub := range rootCmd.Commands() {
		directChildren[sub.Name()] = sub
	}

	for _, name := range []string{"credential-helper", "git-credential"} {
		sub, ok := directChildren[name]
		require.Truef(t, ok, "%q must remain a direct child of Root() for protocol argv[0] rewriting", name)
		assert.Same(t, rootCmd, sub.Parent(), "%q parent must be Root()", name)
		assert.False(t, sub.Hidden, "%q must remain visible on Root()", name)
	}
}
