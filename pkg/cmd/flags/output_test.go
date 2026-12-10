// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package flags

import (
	"bytes"
	"testing"

	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestAddKvxOutputFlags(t *testing.T) {
	var outputFormat string
	var interactive bool
	var expression string

	cmd := &cobra.Command{Use: "test"}
	AddKvxOutputFlags(cmd, &outputFormat, &interactive, &expression)

	// Check flags were added
	outputFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outputFlag)
	assert.Equal(t, "o", outputFlag.Shorthand)
	assert.Equal(t, "auto", outputFlag.DefValue)

	interactiveFlag := cmd.Flags().Lookup("interactive")
	require.NotNil(t, interactiveFlag)
	assert.Equal(t, "i", interactiveFlag.Shorthand)
	assert.Equal(t, "false", interactiveFlag.DefValue)

	expressionFlag := cmd.Flags().Lookup("expression")
	require.NotNil(t, expressionFlag)
	assert.Equal(t, "e", expressionFlag.Shorthand)
	assert.Empty(t, expressionFlag.DefValue)
}

func TestAddKvxOutputFlagsToStruct(t *testing.T) {
	flags := &KvxOutputFlags{}

	cmd := &cobra.Command{Use: "test"}
	AddKvxOutputFlagsToStruct(cmd, flags)

	// Simulate flag parsing
	err := cmd.ParseFlags([]string{"-o", "json", "-i", "-e", "_.name"})
	require.NoError(t, err)

	assert.Equal(t, "json", flags.Output)
	assert.True(t, flags.Interactive)
	assert.Equal(t, "_.name", flags.Expression)

	outFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outFlag)
	assert.Equal(t, []string{"true"}, outFlag.Annotations[KvxOutputFlagAnnotation])
}

func TestKvxOutputFlagAnnotation(t *testing.T) {
	tests := []struct {
		name     string
		register func(cmd *cobra.Command)
		wantMark bool
	}{
		{
			name: "AddKvxOutputFlagsToStruct marks output flag",
			register: func(cmd *cobra.Command) {
				AddKvxOutputFlagsToStruct(cmd, &KvxOutputFlags{})
			},
			wantMark: true,
		},
		{
			name: "AddKvxOutputFlagsToStructWithDefault marks output flag",
			register: func(cmd *cobra.Command) {
				AddKvxOutputFlagsToStructWithDefault(cmd, &KvxOutputFlags{}, "json")
			},
			wantMark: true,
		},
		{
			name: "AddKvxOutputFormatFlagToStruct marks output flag",
			register: func(cmd *cobra.Command) {
				AddKvxOutputFormatFlagToStruct(cmd, &KvxOutputFlags{})
			},
			wantMark: true,
		},
		{
			name: "AddKvxOutputFormatFlagToStructWithFormats marks output flag",
			register: func(cmd *cobra.Command) {
				AddKvxOutputFormatFlagToStructWithFormats(cmd, &KvxOutputFlags{}, []string{"auto", "json"})
			},
			wantMark: true,
		},
		{
			name: "raw --output flag does not carry annotation",
			register: func(cmd *cobra.Command) {
				cmd.Flags().StringP("output", "o", "auto", "Output format: auto, json")
			},
			wantMark: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := &cobra.Command{Use: "test"}
			tt.register(cmd)
			f := cmd.Flags().Lookup("output")
			require.NotNil(t, f)
			if tt.wantMark {
				assert.Equal(t, []string{"true"}, f.Annotations[KvxOutputFlagAnnotation])
			} else {
				assert.Empty(t, f.Annotations[KvxOutputFlagAnnotation])
			}
		})
	}
}

func TestAddKvxOutputFlagsToStructWithDefault(t *testing.T) {
	flags := &KvxOutputFlags{}

	cmd := &cobra.Command{Use: "test"}
	AddKvxOutputFlagsToStructWithDefault(cmd, flags, "json")

	outputFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outputFlag)
	assert.Equal(t, "json", outputFlag.DefValue,
		"DefValue must reflect the pinned default so --help shows it")
	assert.Equal(t, "json", outputFlag.Value.String(),
		"the pinned default must be the initial value")
	assert.False(t, cmd.Flags().Changed("output"),
		"pinning the default must NOT mark the flag as Changed; that flag is reserved for user-supplied -o")

	require.NoError(t, cmd.ParseFlags([]string{}))
	assert.Equal(t, "json", flags.Output,
		"parsing without -o must yield the pinned default")
	assert.False(t, cmd.Flags().Changed("output"),
		"parsing without -o must leave Changed=false so FormatExplicit stays false")

	// User-supplied -o overrides the default and flips Changed to true.
	require.NoError(t, cmd.ParseFlags([]string{"-o", "yaml"}))
	assert.Equal(t, "yaml", flags.Output)
	assert.True(t, cmd.Flags().Changed("output"))
}

func TestValidateKvxOutputFormat(t *testing.T) {
	tests := []struct {
		format  string
		wantErr bool
	}{
		{"", false},        // Empty defaults to auto
		{"auto", false},    //
		{"table", false},   //
		{"list", false},    //
		{"json", false},    //
		{"yaml", false},    //
		{"quiet", false},   //
		{"invalid", true},  //
		{"JSON", true},     // Case sensitive
		{"Table", true},    //
		{"  json  ", true}, // No whitespace trimming
	}

	for _, tt := range tests {
		t.Run(tt.format, func(t *testing.T) {
			err := ValidateKvxOutputFormat(tt.format)
			if tt.wantErr {
				assert.Error(t, err)
				assert.Contains(t, err.Error(), "invalid output format")
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestToKvxOutputOptions(t *testing.T) {
	flags := &KvxOutputFlags{
		Output:      "json",
		Interactive: true,
		Expression:  "_.items",
	}

	opts := ToKvxOutputOptions(flags)

	assert.Equal(t, kvx.OutputFormatJSON, opts.Format)
	assert.True(t, opts.Interactive)
	assert.Equal(t, "_.items", opts.Expression)
	assert.True(t, opts.PrettyPrint) // Default
}

func TestToKvxOutputOptions_AppNameFromFlags(t *testing.T) {
	flags := &KvxOutputFlags{
		Output:  "table",
		AppName: "mycli",
	}

	opts := ToKvxOutputOptions(flags)

	assert.Equal(t, "mycli", opts.AppName)
}

func TestToKvxOutputOptions_AppNameOverriddenByOption(t *testing.T) {
	flags := &KvxOutputFlags{
		Output:  "table",
		AppName: "mycli",
	}

	opts := ToKvxOutputOptions(flags,
		kvx.WithOutputAppName("mycli run solution"),
	)

	assert.Equal(t, "mycli run solution", opts.AppName)
}

func TestToKvxOutputOptions_WithOptions(t *testing.T) {
	flags := &KvxOutputFlags{
		Output:      "yaml",
		Interactive: false,
		Expression:  "",
	}

	opts := ToKvxOutputOptions(flags,
		kvx.WithOutputNoColor(true),
		kvx.WithOutputAppName("test-app"),
	)

	assert.Equal(t, kvx.OutputFormatYAML, opts.Format)
	assert.False(t, opts.Interactive)
	assert.True(t, opts.NoColor)
	assert.Equal(t, "test-app", opts.AppName)
}

func TestToKvxOutputOptions_InvalidFormat(t *testing.T) {
	flags := &KvxOutputFlags{
		Output: "invalid",
	}

	opts := ToKvxOutputOptions(flags)

	// Invalid formats should default to auto
	assert.Equal(t, kvx.OutputFormatAuto, opts.Format)
}

func TestNewKvxOutputOptionsFromFlags(t *testing.T) {
	opts := NewKvxOutputOptionsFromFlags(
		"json",
		true,
		"_.name",
		kvx.WithOutputNoColor(true),
		kvx.WithOutputAppName("my-app"),
	)

	assert.Equal(t, kvx.OutputFormatJSON, opts.Format)
	assert.True(t, opts.Interactive)
	assert.Equal(t, "_.name", opts.Expression)
	assert.True(t, opts.NoColor)
	assert.Equal(t, "my-app", opts.AppName)
	assert.True(t, opts.PrettyPrint) // Default
}

func TestNewKvxOutputOptionsFromFlags_AllFormats(t *testing.T) {
	tests := []struct {
		format   string
		expected kvx.OutputFormat
	}{
		{"auto", kvx.OutputFormatAuto},
		{"table", kvx.OutputFormatTable},
		{"list", kvx.OutputFormatList},
		{"json", kvx.OutputFormatJSON},
		{"yaml", kvx.OutputFormatYAML},
		{"quiet", kvx.OutputFormatQuiet},
		{"", kvx.OutputFormatAuto}, // Empty defaults to auto
	}

	for _, tt := range tests {
		t.Run(tt.format, func(t *testing.T) {
			opts := NewKvxOutputOptionsFromFlags(tt.format, false, "")
			assert.Equal(t, tt.expected, opts.Format)
		})
	}
}

func TestKvxOutputFlags_Zero_Value(t *testing.T) {
	flags := KvxOutputFlags{}

	assert.Empty(t, flags.Output)
	assert.False(t, flags.Interactive)
	assert.Empty(t, flags.Expression)

	// Converting zero value flags should result in auto format
	opts := ToKvxOutputOptions(&flags)
	assert.Equal(t, kvx.OutputFormatAuto, opts.Format)
}

func TestAddKvxOutputFlags_PreRunE_RejectsInvalid(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	cmd := &cobra.Command{Use: "test", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	AddKvxOutputFlagsToStruct(cmd, f)

	cmd.SetArgs([]string{"-o", "bogus"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid output format")
}

func TestAddKvxOutputFlags_PreRunE_AcceptsValid(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	ran := false
	cmd := &cobra.Command{Use: "test", RunE: func(_ *cobra.Command, _ []string) error {
		ran = true
		return nil
	}}
	AddKvxOutputFlagsToStruct(cmd, f)

	cmd.SetArgs([]string{"-o", "json"})
	err := cmd.Execute()
	require.NoError(t, err)
	assert.True(t, ran)
}

func TestAddKvxOutputFlags_PreRunE_ChainsExisting(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	preRan := false
	cmd := &cobra.Command{
		Use:     "test",
		PreRunE: func(_ *cobra.Command, _ []string) error { preRan = true; return nil },
		RunE:    func(_ *cobra.Command, _ []string) error { return nil },
	}
	AddKvxOutputFlagsToStruct(cmd, f)

	cmd.SetArgs([]string{"-o", "yaml"})
	err := cmd.Execute()
	require.NoError(t, err)
	assert.True(t, preRan, "existing PreRunE should have been called")
}

func TestAddKvxOutputFlags_PreRunE_ChainsExistingPreRun(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	preRan := false
	cmd := &cobra.Command{
		Use:    "test",
		PreRun: func(_ *cobra.Command, _ []string) { preRan = true },
		RunE:   func(_ *cobra.Command, _ []string) error { return nil },
	}
	AddKvxOutputFlagsToStruct(cmd, f)

	cmd.SetArgs([]string{"-o", "json"})
	err := cmd.Execute()
	require.NoError(t, err)
	assert.True(t, preRan, "existing PreRun should have been called via chained PreRunE")
}

func TestToKvxOutputOptionsFromCmd_ExplicitFormat(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	cmd := &cobra.Command{
		Use:  "test",
		RunE: func(_ *cobra.Command, _ []string) error { return nil },
	}
	AddKvxOutputFlagsToStruct(cmd, f)

	// Simulate user passing -o json
	cmd.SetArgs([]string{"-o", "json"})
	err := cmd.Execute()
	require.NoError(t, err)

	opts := ToKvxOutputOptionsFromCmd(cmd, f)
	assert.True(t, opts.FormatExplicit, "should be explicit when -o was passed")
	assert.Equal(t, kvx.OutputFormatJSON, opts.Format)
}

func TestToKvxOutputOptionsFromCmd_DefaultFormat(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	cmd := &cobra.Command{
		Use:  "test",
		RunE: func(_ *cobra.Command, _ []string) error { return nil },
	}
	AddKvxOutputFlagsToStruct(cmd, f)

	// No -o flag passed
	cmd.SetArgs([]string{})
	err := cmd.Execute()
	require.NoError(t, err)

	opts := ToKvxOutputOptionsFromCmd(cmd, f)
	assert.False(t, opts.FormatExplicit, "should not be explicit when -o was not passed")
	assert.Equal(t, kvx.OutputFormatAuto, opts.Format)
}

func TestAddKvxOutputFormatFlagToStruct_OnlyRegistersOutput(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	cmd := &cobra.Command{Use: "test"}
	AddKvxOutputFormatFlagToStruct(cmd, f)

	outputFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outputFlag, "output flag must be registered")
	assert.Equal(t, "o", outputFlag.Shorthand)
	assert.Equal(t, "auto", outputFlag.DefValue)

	assert.Nil(t, cmd.Flags().Lookup("interactive"),
		"interactive flag must NOT be registered by the data-only helper")
	assert.Nil(t, cmd.Flags().Lookup("expression"),
		"expression flag must NOT be registered by the data-only helper")
	assert.Nil(t, cmd.Flags().Lookup("where"),
		"where flag must NOT be registered by the data-only helper")
}

func TestAddKvxOutputFormatFlagToStruct_PreRunE_RejectsInvalid(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	cmd := &cobra.Command{Use: "test", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	AddKvxOutputFormatFlagToStruct(cmd, f)

	cmd.SetArgs([]string{"-o", "bogus"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid output format")
}

func TestAddKvxOutputFormatFlagToStruct_PreRunE_AcceptsValid(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	ran := false
	cmd := &cobra.Command{Use: "test", RunE: func(_ *cobra.Command, _ []string) error {
		ran = true
		return nil
	}}
	AddKvxOutputFormatFlagToStruct(cmd, f)

	cmd.SetArgs([]string{"-o", "json"})
	err := cmd.Execute()
	require.NoError(t, err)
	assert.True(t, ran)
	assert.Equal(t, "json", f.Output)
	assert.True(t, f.FormatExplicit)
}

func TestAddKvxOutputFormatFlagToStruct_PreRunE_DefaultFormat(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	cmd := &cobra.Command{Use: "test", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	AddKvxOutputFormatFlagToStruct(cmd, f)

	cmd.SetArgs([]string{})
	err := cmd.Execute()
	require.NoError(t, err)
	assert.Equal(t, "auto", f.Output)
	assert.False(t, f.FormatExplicit,
		"FormatExplicit must be false when the user did not pass -o")
}

func TestAddKvxOutputFormatFlagToStruct_PreRunE_ChainsExisting(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	preRan := false
	cmd := &cobra.Command{
		Use:     "test",
		PreRunE: func(_ *cobra.Command, _ []string) error { preRan = true; return nil },
		RunE:    func(_ *cobra.Command, _ []string) error { return nil },
	}
	AddKvxOutputFormatFlagToStruct(cmd, f)

	cmd.SetArgs([]string{"-o", "yaml"})
	err := cmd.Execute()
	require.NoError(t, err)
	assert.True(t, preRan, "existing PreRunE should have been called")
}

func TestAddKvxOutputFormatFlagToStruct_PreRunE_ChainsExistingPreRun(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	preRan := false
	cmd := &cobra.Command{
		Use:    "test",
		PreRun: func(_ *cobra.Command, _ []string) { preRan = true },
		RunE:   func(_ *cobra.Command, _ []string) error { return nil },
	}
	AddKvxOutputFormatFlagToStruct(cmd, f)

	cmd.SetArgs([]string{"-o", "json"})
	err := cmd.Execute()
	require.NoError(t, err)
	assert.True(t, preRan, "existing PreRun should have been called via chained PreRunE")
}

func TestAddKvxOutputFormatFlagToStruct_ToKvxOutputOptions(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	cmd := &cobra.Command{Use: "test", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	AddKvxOutputFormatFlagToStruct(cmd, f)

	cmd.SetArgs([]string{"-o", "json"})
	require.NoError(t, cmd.Execute())

	opts := ToKvxOutputOptions(f)
	assert.Equal(t, kvx.OutputFormatJSON, opts.Format)
	assert.True(t, opts.FormatExplicit)
	assert.False(t, opts.Interactive, "Interactive stays zero when the flag is not registered")
	assert.Empty(t, opts.Expression, "Expression stays zero when the flag is not registered")
	assert.Empty(t, opts.Where, "Where stays zero when the flag is not registered")
}

func TestValidateKvxOutputFormatIn(t *testing.T) {
	t.Parallel()
	allowed := []string{"auto", "json", "yaml"}

	tests := []struct {
		name    string
		format  string
		allowed []string
		wantErr bool
	}{
		{"empty passes", "", allowed, false},
		{"allowed value passes", "json", allowed, false},
		{"disallowed value fails", "mermaid", allowed, true},
		{"invalid-anywhere fails", "bogus", allowed, true},
		{"nil allowed falls back to base set", "mermaid", nil, false},
		{"empty allowed falls back to base set", "mermaid", []string{}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateKvxOutputFormatIn(tt.format, tt.allowed)
			if tt.wantErr {
				require.Error(t, err)
				assert.Contains(t, err.Error(), "invalid output format")
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func TestAddKvxOutputFormatFlagToStructWithFormats_HelpListsOnlyAllowed(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	cmd := &cobra.Command{Use: "test"}
	AddKvxOutputFormatFlagToStructWithFormats(cmd, f, []string{"auto", "json", "yaml"})

	outputFlag := cmd.Flags().Lookup("output")
	require.NotNil(t, outputFlag)
	assert.Contains(t, outputFlag.Usage, "auto")
	assert.Contains(t, outputFlag.Usage, "json")
	assert.Contains(t, outputFlag.Usage, "yaml")
	assert.NotContains(t, outputFlag.Usage, "mermaid",
		"restricted help text must not advertise excluded formats")
	assert.NotContains(t, outputFlag.Usage, "test",
		"restricted help text must not advertise excluded formats")
}

func TestAddKvxOutputFormatFlagToStructWithFormats_RejectsExcluded(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	cmd := &cobra.Command{Use: "test", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	AddKvxOutputFormatFlagToStructWithFormats(cmd, f, []string{"auto", "json", "yaml"})

	// "mermaid" is a valid kvx format but excluded here, so it must be rejected.
	cmd.SetArgs([]string{"-o", "mermaid"})
	err := cmd.Execute()
	require.Error(t, err)
	assert.Contains(t, err.Error(), "invalid output format: mermaid")
	assert.Contains(t, err.Error(), "auto, json, yaml",
		"error must list the allowed subset so the user sees what IS accepted")
}

func TestAddKvxOutputFormatFlagToStructWithFormats_AcceptsAllowed(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	ran := false
	cmd := &cobra.Command{Use: "test", RunE: func(_ *cobra.Command, _ []string) error {
		ran = true
		return nil
	}}
	AddKvxOutputFormatFlagToStructWithFormats(cmd, f, []string{"auto", "json", "yaml"})

	cmd.SetArgs([]string{"-o", "json"})
	require.NoError(t, cmd.Execute())
	assert.True(t, ran)
	assert.Equal(t, "json", f.Output)
	assert.True(t, f.FormatExplicit)
}

func TestAddKvxOutputFormatFlagToStructWithFormats_EmptyAllowedFallsBackToBase(t *testing.T) {
	t.Parallel()
	f := &KvxOutputFlags{}
	cmd := &cobra.Command{Use: "test", RunE: func(_ *cobra.Command, _ []string) error { return nil }}
	AddKvxOutputFormatFlagToStructWithFormats(cmd, f, nil)

	// With nil allowed, every base format must still pass -- including mermaid.
	cmd.SetArgs([]string{"-o", "mermaid"})
	require.NoError(t, cmd.Execute())
	assert.Equal(t, "mermaid", f.Output)
}

func TestShouldUseKvx(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		flags *KvxOutputFlags
		want  bool
	}{
		{name: "nil flags", flags: nil, want: false},
		{name: "zero value", flags: &KvxOutputFlags{}, want: false},
		{name: "default auto not explicit", flags: &KvxOutputFlags{Output: "auto"}, want: false},
		{name: "explicit auto", flags: &KvxOutputFlags{Output: "auto", FormatExplicit: true}, want: true},
		{name: "non-auto default format", flags: &KvxOutputFlags{Output: "json"}, want: true},
		{name: "quiet format", flags: &KvxOutputFlags{Output: "quiet"}, want: true},
		{name: "tree format", flags: &KvxOutputFlags{Output: "tree"}, want: true},
		{name: "interactive", flags: &KvxOutputFlags{Output: "auto", Interactive: true}, want: true},
		{name: "expression", flags: &KvxOutputFlags{Output: "auto", Expression: "_.items"}, want: true},
		{name: "where", flags: &KvxOutputFlags{Output: "auto", Where: "_.enabled"}, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tt.want, ShouldUseKvx(tt.flags))
		})
	}
}

func TestValidateInteractiveOutputOptions_ErrNonInteractive(t *testing.T) {
	t.Parallel()

	var out bytes.Buffer
	opts := kvx.NewOutputOptions(&terminal.IOStreams{Out: &out})
	opts.Interactive = true

	err := ValidateInteractiveOutputOptions(opts)
	require.Error(t, err)
	require.ErrorIs(t, err, kvx.ErrNonInteractive)
	assert.Equal(t, "interactive mode requires a terminal; use -o json or -o yaml for piped output", err.Error())

	nilOpts := kvx.NewOutputOptions(nil)
	nilOpts.Interactive = true
	nilErr := ValidateInteractiveOutputOptions(nilOpts)
	require.Error(t, nilErr)
	require.ErrorIs(t, nilErr, kvx.ErrNonInteractive)
}
