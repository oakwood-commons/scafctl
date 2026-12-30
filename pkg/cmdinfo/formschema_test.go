// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package cmdinfo

import (
	"testing"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/shellquote"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestBuildCommandFormSchemaAndCollectInteractiveCommands(t *testing.T) {
	t.Parallel()

	t.Run("nil command returns error", func(t *testing.T) {
		t.Parallel()
		_, err := BuildCommandFormSchema(nil)
		require.Error(t, err)
	})

	t.Run("builds flags schema and collects interactive commands with embedder binary name", func(t *testing.T) {
		t.Parallel()
		root := &cobra.Command{Use: "mycli", Short: "Custom CLI"}
		runCmd := &cobra.Command{Use: "run", Short: "Run things", GroupID: "core"}
		solCmd := &cobra.Command{
			Use:     "solution",
			Short:   "Run a solution",
			Example: "mycli run solution -f solution.yaml",
		}
		solCmd.Flags().StringP("file", "f", "", "Solution file path")
		require.NoError(t, solCmd.MarkFlagRequired("file"))
		solCmd.Flags().Bool("dry-run", false, "Simulate execution")
		solCmd.Flags().Int("concurrency", 4, "Max workers")
		solCmd.Flags().Float64("ratio", 0.5, "Split ratio")
		solCmd.Flags().StringSlice("tags", []string{"ci"}, "Filter tags")
		solCmd.Flags().String("secret-debug", "", "Internal debug")
		require.NoError(t, solCmd.Flags().MarkHidden("secret-debug"))

		runCmd.AddCommand(solCmd)
		root.AddCommand(runCmd)

		raw, err := BuildCommandFormSchemaJSON(solCmd)
		require.NoError(t, err)

		_, ds, err := tui.ParseSchemaWithDisplay(raw)
		require.NoError(t, err)
		require.NotNil(t, ds)
		require.NotNil(t, ds.Form)
		assert.Equal(t, "flags", ds.Form.ArgStyle)
		assert.Equal(t, "mycli run solution", ds.Form.CommandPrefix)
		assert.Equal(t, "build", ds.Form.ActionLabel)

		// Required flag "file" comes first; hidden flag is excluded.
		require.Len(t, ds.Form.Fields, 5)
		assert.Equal(t, "file", ds.Form.Fields[0].Name)
		assert.True(t, ds.Form.Fields[0].Required)
		for _, f := range ds.Form.Fields {
			assert.NotEqual(t, "secret-debug", f.Name)
		}

		// CollectInteractiveCommands returns enriched entries.
		leaves := CollectInteractiveCommands(root, true)
		require.Len(t, leaves, 1)
		assert.Equal(t, "mycli run solution", leaves[0].Name)
		assert.Equal(t, "core", leaves[0].Group)
		assert.Contains(t, leaves[0].Examples, "mycli run solution -f solution.yaml")
		require.NotNil(t, leaves[0].FormSchema)
		assert.Contains(t, leaves[0].FormSchema, "x-kvx-form")
	})

	t.Run("marks sensitive CLI flags as writeOnly password and strips ANSI sequences", func(t *testing.T) {
		t.Parallel()
		root := &cobra.Command{Use: "mycli"}
		secretsCmd := &cobra.Command{Use: "secrets"}
		setCmd := &cobra.Command{Use: "set", Short: "Store\x1b[31m secret\x1b[0m"}
		setCmd.Flags().String("value", "default-secret", "Secret plaintext value")
		setCmd.Flags().String("password", "pw-default", "Encryption password")
		setCmd.Flags().String("federated-token", "", "OIDC token")
		setCmd.Flags().String("name", "my-key", "Secret name")
		secretsCmd.AddCommand(setCmd)
		root.AddCommand(secretsCmd)

		raw, err := BuildCommandFormSchemaJSON(setCmd)
		require.NoError(t, err)
		assert.NotContains(t, string(raw), "default-secret")
		assert.NotContains(t, string(raw), "pw-default")
		assert.NotContains(t, string(raw), "[31m")

		_, ds, err := tui.ParseSchemaWithDisplay(raw)
		require.NoError(t, err)
		require.NotNil(t, ds.Form)
		assert.Equal(t, "Store secret", ds.Form.Description)

		byName := make(map[string]tui.FormFieldSchema, len(ds.Form.Fields))
		for _, f := range ds.Form.Fields {
			byName[f.Name] = f
		}
		assert.True(t, byName["value"].IsSecret())
		assert.True(t, byName["password"].IsSecret())
		assert.True(t, byName["federated-token"].IsSecret())
		assert.False(t, byName["name"].IsSecret())
	})

	t.Run("includes inherited and own persistent flags with local shadowing", func(t *testing.T) {
		t.Parallel()
		root := &cobra.Command{Use: "mycli"}
		root.PersistentFlags().String("config", "", "Config file")
		root.PersistentFlags().String("cwd", "", "Working directory")
		root.PersistentFlags().String("auth-profile", "", "Auth profile")
		root.PersistentFlags().String("output", "auto", "Root output format")

		parent := &cobra.Command{Use: "diff"}
		parent.PersistentFlags().Bool("no-color", false, "Disable color")

		leaf := &cobra.Command{Use: "solution"}
		leaf.Flags().String("output", "text", "Local overridden output format")
		leaf.PersistentFlags().Bool("verbose", false, "Leaf persistent flag")
		parent.AddCommand(leaf)
		root.AddCommand(parent)

		schema, err := BuildCommandFormSchema(leaf)
		require.NoError(t, err)
		props, ok := schema["properties"].(map[string]any)
		require.True(t, ok)

		assert.Contains(t, props, "config")
		assert.Contains(t, props, "cwd")
		assert.Contains(t, props, "auth-profile")
		assert.Contains(t, props, "no-color")
		assert.Contains(t, props, "verbose")
		// Local flag shadows root persistent flag of the same name.
		outProp, ok := props["output"].(map[string]any)
		require.True(t, ok)
		assert.Equal(t, "text", outProp["default"])
		assert.Equal(t, "Local overridden output format", outProp["description"])
	})

	t.Run("formats StringArray as repeated flags and StringSlice as comma-joined", func(t *testing.T) {
		t.Parallel()
		root := &cobra.Command{Use: "mycli"}
		root.PersistentFlags().String("cwd", "", "Working directory")
		diffCmd := &cobra.Command{Use: "diff"}
		solCmd := &cobra.Command{Use: "solution"}
		solCmd.Flags().StringArrayP("file", "f", nil, "Solution files to compare")
		solCmd.Flags().StringSlice("tag", nil, "Filter tags")
		solCmd.Flags().Bool("dry-run", false, "Dry run")
		solCmd.Flags().String("api-token", "", "Secret token")
		diffCmd.AddCommand(solCmd)
		root.AddCommand(diffCmd)

		schema, err := BuildCommandFormSchema(solCmd)
		require.NoError(t, err)
		props := schema["properties"].(map[string]any)
		assert.Equal(t, "stringarray", props["file"].(map[string]any)["x-flag-type"])
		assert.Equal(t, "stringslice", props["tag"].(map[string]any)["x-flag-type"])

		formatted := FormatCommandFromFormValues(solCmd, map[string]any{
			"file":      []string{"a.yaml", "path with  two spaces/b.yaml"},
			"tag":       []string{"ci", "prod"},
			"dry-run":   true,
			"cwd":       "/work/dir",
			"api-token": "super-secret",
		})
		assert.Contains(t, formatted, `--file a.yaml --file "path with  two spaces/b.yaml"`)
		assert.NotContains(t, formatted, "a.yaml,path")
		assert.Contains(t, formatted, "--tag "+shellquote.Quote("ci,prod"))
		assert.Contains(t, formatted, "--dry-run")
		assert.Contains(t, formatted, "--cwd /work/dir")
		assert.Contains(t, formatted, "--api-token '"+maskedSecretPlaceholder+"'")
		assert.NotContains(t, formatted, "super-secret")

		formatter := BuildCommandFormFormatter(solCmd)
		require.NotNil(t, formatter)
		posixCmd := formatter.FormatCommandWithDialect(map[string]any{
			"file": []string{"my world is 'cool'", "it's $HOME"},
			"tag":  []string{"ci", "prod"},
		}, shellquote.DialectPOSIX)
		assert.Contains(t, posixCmd, `--file "my world is 'cool'" --file 'it'\''s $HOME'`)
		assert.Contains(t, posixCmd, `--tag ci,prod`)

		pwshCmd := formatter.FormatCommandWithDialect(map[string]any{
			"file": []string{"my world is 'cool'", "it's $HOME"},
			"tag":  []string{"ci", "prod"},
		}, shellquote.DialectPowerShell)
		assert.Contains(t, pwshCmd, `--file "my world is 'cool'" --file 'it''s $HOME'`)
		assert.Contains(t, pwshCmd, `--tag "ci,prod"`)
	})
}
