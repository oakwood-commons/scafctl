// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package flags provides shared flag helpers for scafctl commands.
package flags

import (
	"fmt"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/spf13/cobra"
)

// KvxOutputFlagAnnotation is set on the --output flag registered by the
// KvxOutputFlags struct helpers so contract tests can verify kvx wiring
// without executing command PreRunE hooks.
const KvxOutputFlagAnnotation = "scafctl.io/kvx-output"

func markKvxOutputFlag(cmd *cobra.Command) {
	f := cmd.Flags().Lookup("output")
	if f == nil {
		return
	}
	if f.Annotations == nil {
		f.Annotations = map[string][]string{}
	}
	f.Annotations[KvxOutputFlagAnnotation] = []string{"true"}
}

// KvxOutputFlags holds the flag values for kvx-enabled output.
// This struct is typically embedded in command options structs.
type KvxOutputFlags struct {
	// Output specifies the output format (auto, table, list, card, tree, graph, mermaid, text, json, yaml, csv, toml, quiet, test)
	Output string `json:"output,omitempty" yaml:"output,omitempty" doc:"Output format" example:"auto" maxLength:"10"`

	// Interactive enables the kvx TUI for data exploration
	Interactive bool `json:"interactive,omitempty" yaml:"interactive,omitempty" doc:"Launch interactive TUI mode"`

	// Expression is a CEL expression to filter/transform output
	Expression string `json:"expression,omitempty" yaml:"expression,omitempty" doc:"CEL expression to filter output" example:"_.database" maxLength:"4096"`

	// Where is a per-item CEL boolean filter applied to list data
	Where string `json:"where,omitempty" yaml:"where,omitempty" doc:"Per-item CEL filter for list data" example:"_.enabled" maxLength:"4096"`

	// FormatExplicit is true when the user explicitly set -o on the command line.
	// Set automatically by the PreRunE hook via cobra Changed().
	FormatExplicit bool `json:"-" yaml:"-"`

	// AppName is the binary name shown in table headers and TUI title.
	// Not a CLI flag -- set programmatically from settings.Run.BinaryName.
	AppName string `json:"-" yaml:"-"`
}

// AddKvxOutputFlags adds kvx-enabled output flags to a command.
// It sets up the standard -o/--output, -i/--interactive, and -e/--expression flags.
//
// Parameters:
//   - cmd: The cobra command to add flags to
//   - outputFormat: Pointer to store the output format value (default: "auto")
//   - interactive: Pointer to store the interactive mode value (default: false)
//   - expression: Pointer to store the CEL expression value (default: "")
func AddKvxOutputFlags(cmd *cobra.Command, outputFormat *string, interactive *bool, expression *string) {
	AddKvxOutputFlagsWithWhere(cmd, outputFormat, interactive, expression, nil)
}

// AddKvxOutputFlagsWithWhere adds kvx-enabled output flags including the --where per-item filter.
// It also registers a PreRunE hook that validates the output format before the command runs.
func AddKvxOutputFlagsWithWhere(cmd *cobra.Command, outputFormat *string, interactive *bool, expression, where *string) {
	validFormats := kvx.BaseOutputFormats()

	cmd.Flags().StringVarP(outputFormat, "output", "o", "auto",
		fmt.Sprintf("Output format: %s", strings.Join(validFormats, ", ")))

	cmd.Flags().BoolVarP(interactive, "interactive", "i", false,
		"Launch interactive viewer to explore results (requires terminal)")

	cmd.Flags().StringVarP(expression, "expression", "e", "",
		"CEL expression to filter/transform output data (e.g., '_.items.filter(x, x.enabled)')")

	if where != nil {
		cmd.Flags().StringVarP(where, "where", "w", "",
			"Per-item CEL boolean filter for list data (no-op on objects/scalars; e.g., '_.enabled')")
	}

	// Chain a PreRunE that validates the output format flag.
	// Cobra uses else-if between PreRunE and PreRun, so if we set PreRunE we
	// must also call any existing PreRun/PreRunE to avoid swallowing them.
	existingE := cmd.PreRunE
	existingPre := cmd.PreRun
	cmd.PreRunE = func(cmd *cobra.Command, args []string) error {
		if err := ValidateKvxOutputFormat(*outputFormat); err != nil {
			return err
		}
		if existingE != nil {
			return existingE(cmd, args)
		}
		if existingPre != nil {
			existingPre(cmd, args)
		}
		return nil
	}
}

// AddKvxOutputFlagsToStruct adds kvx-enabled output flags to a command using a KvxOutputFlags struct.
// This is a convenience function when using the KvxOutputFlags struct directly.
func AddKvxOutputFlagsToStruct(cmd *cobra.Command, flags *KvxOutputFlags) {
	AddKvxOutputFlagsWithWhere(cmd, &flags.Output, &flags.Interactive, &flags.Expression, &flags.Where)
	markKvxOutputFlag(cmd)

	// Chain an additional PreRunE to detect explicit -o flag usage.
	// AddKvxOutputFlagsWithWhere already set a PreRunE for validation;
	// we wrap it to also populate FormatExplicit before the command runs.
	existing := cmd.PreRunE
	cmd.PreRunE = func(cmd *cobra.Command, args []string) error {
		flags.FormatExplicit = cmd.Flags().Changed("output")
		if existing != nil {
			return existing(cmd, args)
		}
		return nil
	}
}

// AddKvxOutputFlagsToStructWithDefault behaves like AddKvxOutputFlagsToStruct
// but pins the -o default to a specific non-"auto" format. Use for commands
// whose canonical usage is machine-consumed (e.g. `scafctl config schema >
// file.json`) where the auto/TTY fallback would silently break piped output.
//
// This intentionally uses `Flag.Value.Set` -- NOT `FlagSet.Set` -- because the
// former does not mark the flag as `Changed`, so `FormatExplicit` still reflects
// whether the user explicitly passed -o on the command line.
func AddKvxOutputFlagsToStructWithDefault(cmd *cobra.Command, flags *KvxOutputFlags, defaultFormat string) {
	AddKvxOutputFlagsToStruct(cmd, flags)
	f := cmd.Flags().Lookup("output")
	if f == nil {
		return
	}
	f.DefValue = defaultFormat
	_ = f.Value.Set(defaultFormat)
}

// AddKvxOutputFormatFlagToStruct is like AddKvxOutputFlagsToStruct but exposes
// ONLY -o/--output. It skips -i/--interactive, -e/--expression, and
// -w/--where, which make no sense for commands whose result is a single
// object or scalar (e.g. pass/fail validators). The Output field is still
// parsed, FormatExplicit is still populated, and format validation still runs
// via the same PreRunE chain as the full-flag helper.
func AddKvxOutputFormatFlagToStruct(cmd *cobra.Command, flags *KvxOutputFlags) {
	addKvxOutputFormatFlag(cmd, flags, kvx.BaseOutputFormats())
}

// AddKvxOutputFormatFlagToStructWithFormats is like AddKvxOutputFormatFlagToStruct
// but restricts both the help text and PreRunE validation to the given subset
// of kvx format names. Use when a command only produces meaningful output for
// a subset of the supported kvx formats (for example, a scalar validator that
// only renders usefully as auto/json/yaml/csv/toml/text/quiet).
//
// If allowed is empty the full BaseOutputFormats() set is used, matching the
// non-restricted helper. Format names outside allowed are rejected at parse
// time with the same "invalid output format" error as the generic validator.
func AddKvxOutputFormatFlagToStructWithFormats(cmd *cobra.Command, flags *KvxOutputFlags, allowed []string) {
	if len(allowed) == 0 {
		allowed = kvx.BaseOutputFormats()
	}
	addKvxOutputFormatFlag(cmd, flags, allowed)
}

// addKvxOutputFormatFlag is the shared implementation for the data-only
// helpers; it builds the -o flag with the given allowed-format list and
// chains a PreRunE that validates against the same list and populates
// FormatExplicit.
func addKvxOutputFormatFlag(cmd *cobra.Command, flags *KvxOutputFlags, allowed []string) {
	cmd.Flags().StringVarP(&flags.Output, "output", "o", "auto",
		fmt.Sprintf("Output format: %s", strings.Join(allowed, ", ")))
	markKvxOutputFlag(cmd)

	existingE := cmd.PreRunE
	existingPre := cmd.PreRun
	cmd.PreRunE = func(cmd *cobra.Command, args []string) error {
		if err := ValidateKvxOutputFormatIn(flags.Output, allowed); err != nil {
			return err
		}
		flags.FormatExplicit = cmd.Flags().Changed("output")
		if existingE != nil {
			return existingE(cmd, args)
		}
		if existingPre != nil {
			existingPre(cmd, args)
		}
		return nil
	}
}

// ValidateKvxOutputFormat validates the output format string.
// Returns an error if the format is not a valid output format.
func ValidateKvxOutputFormat(format string) error {
	if format == "" {
		return nil // Empty defaults to auto
	}

	validFormats := kvx.BaseOutputFormats()
	for _, valid := range validFormats {
		if format == valid {
			return nil
		}
	}

	return fmt.Errorf("invalid output format: %s (valid: %s)", format, strings.Join(validFormats, ", "))
}

// ValidateKvxOutputFormatIn validates the output format against an explicit
// allow-list. An empty format is treated as auto and passes. An empty allowed
// list falls back to the full BaseOutputFormats() set so callers can safely
// pass a nil slice to opt out of restriction.
func ValidateKvxOutputFormatIn(format string, allowed []string) error {
	if format == "" {
		return nil
	}
	if len(allowed) == 0 {
		allowed = kvx.BaseOutputFormats()
	}
	for _, valid := range allowed {
		if format == valid {
			return nil
		}
	}
	return fmt.Errorf("invalid output format: %s (valid: %s)", format, strings.Join(allowed, ", "))
}

// ToKvxOutputOptions converts flag values to OutputOptions for writing output.
// This creates a fully configured OutputOptions instance from flag values.
// If the output format is unrecognized, it silently defaults to auto.
// Use [ValidateKvxOutputFormat] in the command's RunE to reject invalid formats early.
func ToKvxOutputOptions(flags *KvxOutputFlags, opts ...kvx.OutputOption) *kvx.OutputOptions {
	kvxOpts := &kvx.OutputOptions{
		Interactive: flags.Interactive,
		Expression:  flags.Expression,
		Where:       flags.Where,
		PrettyPrint: true,
		AppName:     flags.AppName,
	}

	// Parse format string to OutputFormat
	if f, ok := kvx.ParseOutputFormat(flags.Output); ok {
		kvxOpts.Format = f
	} else {
		kvxOpts.Format = kvx.OutputFormatAuto
	}
	kvxOpts.FormatExplicit = flags.FormatExplicit

	// Apply additional options
	for _, opt := range opts {
		opt(kvxOpts)
	}

	return kvxOpts
}

// ShouldUseKvx reports whether the user requested any kvx-driven output mode
// (interactive TUI, CEL expression, per-item where filter, or an explicit/non-auto
// output format). Commands that emit bespoke human prose by default use this
// predicate to decide when to hand structured data to kvx instead.
func ShouldUseKvx(f *KvxOutputFlags) bool {
	if f == nil {
		return false
	}
	return f.Interactive || f.Expression != "" || f.Where != "" || f.FormatExplicit || (f.Output != "" && f.Output != "auto")
}

// ShouldLaunchInteractiveForm reports whether a command should open an
// interactive x-kvx-form TUI rather than rendering a structured, filtered,
// quiet, text, card, or graph output format.
func ShouldLaunchInteractiveForm(f *KvxOutputFlags) bool {
	if f == nil || !f.Interactive || f.Expression != "" || f.Where != "" {
		return false
	}
	if f.FormatExplicit && f.Output != "" && f.Output != string(kvx.OutputFormatAuto) {
		return false
	}
	return f.Output == "" || f.Output == string(kvx.OutputFormatAuto)
}

// ValidateInteractiveOutputOptions checks whether interactive TUI rendering
// requires a terminal before a workflow command executes side effects.
// Formats handled before interactive rendering (quiet, test, text) are allowed.
func ValidateInteractiveOutputOptions(outputOpts *kvx.OutputOptions) error {
	if outputOpts == nil || !outputOpts.Interactive {
		return nil
	}
	if outputOpts.Format == kvx.OutputFormatQuiet ||
		outputOpts.Format == kvx.OutputFormatTest ||
		outputOpts.Format == kvx.OutputFormatText {
		return nil
	}
	if outputOpts.IOStreams == nil || outputOpts.IOStreams.Out == nil || !kvx.IsTerminal(outputOpts.IOStreams.Out) {
		return fmt.Errorf("interactive mode requires a terminal; use -o json or -o yaml for piped output")
	}
	return nil
}

// ValidateMutatingOutputOptions checks kvx output preconditions (unsupported
// -o test format and non-TTY -i/--interactive) before a command performs
// filesystem, credential-cache, or remote-registry mutations.
func ValidateMutatingOutputOptions(outputOpts *kvx.OutputOptions) error {
	if outputOpts == nil {
		return nil
	}
	if outputOpts.Format == kvx.OutputFormatTest {
		return fmt.Errorf("output format %q is not supported by this command", kvx.OutputFormatTest)
	}
	return ValidateInteractiveOutputOptions(outputOpts)
}

// ToKvxOutputOptionsFromCmd converts flag values to OutputOptions, auto-detecting
// whether -o was explicitly set by checking cmd.Flags().Changed("output").
func ToKvxOutputOptionsFromCmd(cmd *cobra.Command, flags *KvxOutputFlags, opts ...kvx.OutputOption) *kvx.OutputOptions {
	flags.FormatExplicit = cmd.Flags().Changed("output")
	return ToKvxOutputOptions(flags, opts...)
}

// NewKvxOutputOptionsFromFlags creates a new OutputOptions from command flags and options.
//
// Deprecated: Use [ToKvxOutputOptions] or [ToKvxOutputOptionsFromCmd] instead so
// Where, FormatExplicit, and AppName are preserved.
func NewKvxOutputOptionsFromFlags(
	outputFormat string,
	interactive bool,
	expression string,
	opts ...kvx.OutputOption,
) *kvx.OutputOptions {
	flags := &KvxOutputFlags{
		Output:      outputFormat,
		Interactive: interactive,
		Expression:  expression,
	}
	return ToKvxOutputOptions(flags, opts...)
}
