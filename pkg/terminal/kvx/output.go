// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package kvx

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

// OutputFormat represents supported output formats for command output.
type OutputFormat string

const (
	// OutputFormatAuto lets kvx choose the best visual format (table or list)
	// based on the data shape. This is the default.
	OutputFormatAuto OutputFormat = "auto"

	// OutputFormatTable uses kvx bordered table view
	OutputFormatTable OutputFormat = "table"

	// OutputFormatList uses kvx list view for key-value display
	OutputFormatList OutputFormat = "list"

	// OutputFormatJSON outputs as JSON (for piping/scripting)
	OutputFormatJSON OutputFormat = "json"

	// OutputFormatYAML outputs as YAML (for piping/scripting)
	OutputFormatYAML OutputFormat = "yaml"

	// OutputFormatQuiet suppresses all output (exit code only)
	OutputFormatQuiet OutputFormat = "quiet"

	// OutputFormatTest generates a functional test definition from the command output.
	// The command is executed normally and the result is used to derive CEL assertions,
	// write a snapshot golden file to testdata/, and emit test YAML to stdout.
	OutputFormatTest OutputFormat = "test"

	// OutputFormatTree renders data as an ASCII tree structure
	OutputFormatTree OutputFormat = "tree"

	// OutputFormatMermaid renders data as a Mermaid flowchart diagram
	OutputFormatMermaid OutputFormat = "mermaid"

	// OutputFormatText renders a plain ASCII table without TUI or borders.
	// Works in any context (TTY and non-TTY) and is the fallback for
	// table/auto formats when output is piped.
	OutputFormatText OutputFormat = "text"

	// OutputFormatCSV outputs as comma-separated values (for spreadsheets/scripting)
	OutputFormatCSV OutputFormat = "csv"

	// OutputFormatTOML outputs as TOML (for config files/scripting)
	OutputFormatTOML OutputFormat = "toml"

	// OutputFormatCard renders a single object (or slice of objects) as an unclipped
	// width-wrapped x-kvx-detail card.
	OutputFormatCard OutputFormat = "card"

	// OutputFormatGraph renders a phased DAG visualization using x-kvx-graph.
	OutputFormatGraph OutputFormat = "graph"

	// FormatCard aliases OutputFormatCard for parity with upstream kvx's tui.FormatCard.
	FormatCard OutputFormat = OutputFormatCard

	// FormatGraph aliases OutputFormatGraph for parity with upstream kvx's tui.FormatGraph.
	FormatGraph OutputFormat = OutputFormatGraph

	// DisplayLayoutInline renders fields inline separated by middle dots.
	DisplayLayoutInline = tui.DisplayLayoutInline

	// DisplayLayoutParagraph renders fields as word-wrapped paragraphs.
	DisplayLayoutParagraph = tui.DisplayLayoutParagraph

	// DisplayLayoutTags renders array fields as styled tag chips.
	DisplayLayoutTags = tui.DisplayLayoutTags

	// DisplayLayoutTable renders fields as a key-value or nested columnar table.
	DisplayLayoutTable = tui.DisplayLayoutTable

	// DisplayLayoutCode renders command strings or code snippets as indented code blocks.
	DisplayLayoutCode = tui.DisplayLayoutCode
)

const (
	// minColumnWidth is the minimum average characters per column before
	// writeText switches from table to list rendering. Tables with very
	// narrow columns become unreadable.
	minColumnWidth = 10

	// defaultTermWidth is assumed when the terminal width cannot be detected.
	defaultTermWidth = 80
)

// String returns the string representation of the output format.
func (f OutputFormat) String() string {
	return string(f)
}

// BaseOutputFormats returns the common output formats supported by data-outputting commands.
// This list is used for flag validation and help text generation.
func BaseOutputFormats() []string {
	return []string{
		string(OutputFormatAuto),
		string(OutputFormatTable),
		string(OutputFormatList),
		string(OutputFormatCard),
		string(OutputFormatTree),
		string(OutputFormatGraph),
		string(OutputFormatMermaid),
		string(OutputFormatText),
		string(OutputFormatJSON),
		string(OutputFormatYAML),
		string(OutputFormatCSV),
		string(OutputFormatTOML),
		string(OutputFormatQuiet),
		string(OutputFormatTest),
	}
}

// IsStructuredFormat returns true if the format produces machine-readable or
// text-only output (json, yaml, mermaid) rather than interactive TUI or
// bordered table output. Mermaid is included because it is a piping-friendly
// plain-text format even though Write() routes it through the kvx renderer.
func IsStructuredFormat(format OutputFormat) bool {
	return format == OutputFormatJSON || format == OutputFormatYAML || format == OutputFormatMermaid || format == OutputFormatCSV || format == OutputFormatTOML
}

// scalarValue unwraps pointers and interfaces to extract an underlying scalar
// value (string, bool, number, or nil). Non-scalar values return (nil, false).
func scalarValue(data any) (any, bool) {
	if data == nil {
		return nil, true
	}
	v := reflect.ValueOf(data)
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil, true
		}
		v = v.Elem()
	}
	switch v.Kind() { //nolint:exhaustive // only scalar kinds are relevant
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return v.Interface(), true
	default:
		return nil, false
	}
}

// scalarSliceElements returns the dereferenced scalar elements of any non-empty
// slice or array (such as []any, []string, []int, []*int) whose elements are
// all scalars. Byte slices ([]byte / []uint8) are excluded because they
// represent binary data.
func scalarSliceElements(data any) ([]any, bool) {
	if data == nil {
		return nil, false
	}
	v := reflect.ValueOf(data)
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		if v.IsNil() {
			return nil, false
		}
		v = v.Elem()
	}
	if v.Kind() != reflect.Slice && v.Kind() != reflect.Array {
		return nil, false
	}
	if v.Type().Elem().Kind() == reflect.Uint8 {
		return nil, false
	}
	n := v.Len()
	if n == 0 {
		return nil, false
	}
	elems := make([]any, n)
	for i := range n {
		elem, ok := scalarValue(v.Index(i).Interface())
		if !ok {
			return nil, false
		}
		elems[i] = elem
	}
	return elems, true
}

// dominantArray checks if data is a map[string]any with exactly one field
// whose value is a non-empty []any of objects (maps). If found, it returns
// the array and the remaining scalar summary fields. This enables writeText
// to render the array as a columnar table with a summary header, matching
// the pattern used by kubectl and gh for wrapper-style command output
// (e.g., {"file":"x.yaml","findings":[...],"errorCount":2}).
func dominantArray(data any) (arr []any, summary map[string]any, ok bool) {
	m, isMap := data.(map[string]any)
	if !isMap || len(m) == 0 {
		return nil, nil, false
	}

	var arrayKey string
	var arrayVal []any
	for k, v := range m {
		if a, aOk := v.([]any); aOk && len(a) > 0 {
			// Require at least one element to be a map (object).
			if _, mOk := a[0].(map[string]any); mOk {
				if arrayKey != "" {
					// Multiple array-of-objects fields -- ambiguous, bail out.
					return nil, nil, false
				}
				arrayKey = k
				arrayVal = a
			}
		}
	}
	if arrayKey == "" {
		return nil, nil, false
	}

	summary = make(map[string]any, len(m)-1)
	for k, v := range m {
		if k != arrayKey {
			summary[k] = v
		}
	}
	return arrayVal, summary, true
}

// IsKvxFormat returns true if the format uses kvx visual output (auto, table, list, card, tree, or graph).
// These formats render human-readable output to the terminal.
func IsKvxFormat(format OutputFormat) bool {
	return format == OutputFormatAuto || format == OutputFormatTable || format == OutputFormatList || format == OutputFormatCard || format == OutputFormatTree || format == OutputFormatGraph || format == ""
}

// IsDiagramFormat returns true if the format renders a terminal diagram (tree or graph)
// that bypasses human section headers and tabular column projections.
func IsDiagramFormat(format OutputFormat) bool {
	return format == OutputFormatTree || format == OutputFormatGraph
}

// IsAutoFormat returns true if the format uses automatic layout selection.
func IsAutoFormat(format OutputFormat) bool {
	return format == OutputFormatAuto || format == ""
}

// IsListFormat returns true if the format uses kvx list output.
func IsListFormat(format OutputFormat) bool {
	return format == OutputFormatList
}

// IsQuietFormat returns true if the format suppresses output.
func IsQuietFormat(format OutputFormat) bool {
	return format == OutputFormatQuiet
}

// ParseOutputFormat parses a string into an OutputFormat.
// It returns the format and whether it was recognized.
func ParseOutputFormat(s string) (OutputFormat, bool) {
	switch s {
	case "auto", "":
		return OutputFormatAuto, true
	case "table":
		return OutputFormatTable, true
	case "list":
		return OutputFormatList, true
	case "json":
		return OutputFormatJSON, true
	case "yaml":
		return OutputFormatYAML, true
	case "quiet":
		return OutputFormatQuiet, true
	case "test":
		return OutputFormatTest, true
	case "tree":
		return OutputFormatTree, true
	case "mermaid":
		return OutputFormatMermaid, true
	case "text":
		return OutputFormatText, true
	case "csv":
		return OutputFormatCSV, true
	case "toml":
		return OutputFormatTOML, true
	case "card":
		return OutputFormatCard, true
	case "graph":
		return OutputFormatGraph, true
	default:
		return "", false
	}
}

// OutputOptions configures kvx-enabled output behavior for commands.
// It provides a unified way to handle table, interactive, JSON, and YAML output
// with CEL expression filtering support.
type OutputOptions struct {
	// Ctx is the context for CEL expression evaluation.
	// This enables context-dependent features like debug.out when Writer is in context.
	// If nil, context.Background() is used.
	Ctx context.Context `json:"-" yaml:"-"`

	// IOStreams provides input/output streams for the command
	IOStreams *terminal.IOStreams `json:"-" yaml:"-"`

	// Writer is the CLI writer used by context-aware CEL functions such as debug.out.
	// When nil, buildViewerOptions falls back to writer.FromContext(Ctx).
	Writer *writer.Writer `json:"-" yaml:"-"`

	// Format specifies the output format (auto, table, list, card, tree, graph, mermaid, text, json, yaml, csv, toml, quiet, test)
	Format OutputFormat `json:"format,omitempty" yaml:"format,omitempty" doc:"Output format" example:"table" maxLength:"10"`

	// FormatExplicit is true when the user explicitly set -o on the command line.
	// This distinguishes "auto by default" from "user chose auto" for fallback behavior.
	FormatExplicit bool `json:"-" yaml:"-"`

	// Interactive launches the kvx TUI for data exploration
	Interactive bool `json:"interactive,omitempty" yaml:"interactive,omitempty" doc:"Launch interactive TUI mode"`

	// Expression is a CEL expression to filter/transform output data
	Expression string `json:"expression,omitempty" yaml:"expression,omitempty" doc:"CEL expression to filter output" example:"_.database" maxLength:"4096"`

	// Where is a per-item CEL boolean filter applied to list data before rendering.
	// Each item is tested individually; only items where the expression evaluates to true are kept.
	Where string `json:"where,omitempty" yaml:"where,omitempty" doc:"Per-item CEL filter for list data" example:"_.enabled" maxLength:"4096"`

	// NoColor disables colored output
	NoColor bool `json:"noColor,omitempty" yaml:"noColor,omitempty" doc:"Disable colored output"`

	// AppName is shown in the TUI title
	AppName string `json:"appName,omitempty" yaml:"appName,omitempty" doc:"Application name for TUI title" example:"scafctl run solution" maxLength:"100"`

	// HelpTitle is the help section title in interactive mode
	HelpTitle string `json:"helpTitle,omitempty" yaml:"helpTitle,omitempty" doc:"Help section title for TUI" example:"Resolver Results" maxLength:"100"`

	// HelpLines are help text lines shown in interactive mode
	HelpLines []string `json:"helpLines,omitempty" yaml:"helpLines,omitempty" doc:"Help text lines for TUI" maxItems:"20"`

	// Theme is the color theme for interactive mode (dark, warm, cool, midnight)
	Theme string `json:"theme,omitempty" yaml:"theme,omitempty" doc:"Color theme for TUI" example:"dark" maxLength:"20"`

	// PrettyPrint enables indented JSON output
	PrettyPrint bool `json:"prettyPrint,omitempty" yaml:"prettyPrint,omitempty" doc:"Enable indented JSON output"`

	// ColumnOrder specifies the preferred display order of columns for table rendering.
	// Fields not listed are appended in their natural order.
	ColumnOrder []string `json:"columnOrder,omitempty" yaml:"columnOrder,omitempty" doc:"Preferred column display order for table rendering"`

	// ColumnHints provides per-column display customizations (header rename, max width, alignment, visibility).
	// Use SchemaJSON for a declarative alternative derived from a JSON Schema.
	ColumnHints map[string]tui.ColumnHint `json:"-" yaml:"-" doc:"Per-column display hints"`

	// SchemaJSON is a JSON Schema document used to derive column display hints.
	// Parsed via tui.ParseSchema; any ColumnHints set directly take precedence
	// over schema-derived hints on a per-key basis.
	SchemaJSON []byte `json:"-" yaml:"-" doc:"JSON Schema for deriving column display hints"`

	// DisplaySchemaJSON is a JSON Schema document with x-kvx-* vendor extensions
	// that control the interactive TUI's card-list and detail view rendering.
	// Parsed via tui.ParseSchemaWithDisplay for use in interactive mode.
	// When set, the TUI renders arrays as a scrollable card list with sectioned
	// detail views instead of the default KEY/VALUE table.
	DisplaySchemaJSON []byte `json:"-" yaml:"-" doc:"JSON Schema with x-kvx-* extensions for rich TUI rendering"`

	// DisplaySchema provides a pre-parsed or programmatically constructed kvx DisplaySchema.
	// Takes precedence over DisplaySchemaJSON when set.
	DisplaySchema *tui.DisplaySchema `json:"-" yaml:"-"`

	// Width is the terminal width override (0 = auto-detect).
	Width int `json:"-" yaml:"-"`

	// Height is the terminal height override (0 = auto-detect).
	Height int `json:"-" yaml:"-"`

	// SplitPreview controls interactive master-detail split-pane preview ("auto", "always", "off").
	SplitPreview string `json:"-" yaml:"-"`

	// SplitRatio controls the left-pane width ratio for split preview (0.2..0.8).
	SplitRatio float64 `json:"-" yaml:"-"`

	// OnFormSubmit is an optional callback invoked when an interactive x-kvx-form submits.
	OnFormSubmit tui.FormSubmitFunc `json:"-" yaml:"-"`

	// OnFormPreview is an optional callback invoked when an interactive x-kvx-form previews.
	OnFormPreview tui.FormPreviewFunc `json:"-" yaml:"-"`

	// Updates is an optional channel streaming live root snapshots into an interactive TUI.
	Updates <-chan any `json:"-" yaml:"-"`

	// StartKeys supplies scripted keystrokes for interactive snapshot tests.
	StartKeys []string `json:"-" yaml:"-"`

	// ColumnarMode controls when arrays of objects render as multi-column tables.
	// Valid values: "auto" (default), "always", "never".
	// Use "always" when the data is intentionally multi-column regardless of key homogeneity.
	ColumnarMode string `json:"columnarMode,omitempty" yaml:"columnarMode,omitempty" doc:"Columnar rendering mode: auto, always, never" example:"always" maxLength:"10"`

	// ArrayStyle controls how array indices are displayed in list and table rendering.
	// Valid values: "index" (default), "numbered", "bullet", "none".
	ArrayStyle string `json:"arrayStyle,omitempty" yaml:"arrayStyle,omitempty" doc:"Array index style for list rendering: index, numbered, bullet, none" example:"bullet" maxLength:"10"`

	// GroupBy partitions tabular/list rows into labeled sections by this field name.
	// Overrides x-kvx-groupBy in DisplaySchemaJSON when non-empty.
	GroupBy string `json:"groupBy,omitempty" yaml:"groupBy,omitempty" doc:"Field name to group table/list rows by" example:"category" maxLength:"64"`

	// SummaryFooter is an optional one-line summary rendered below human output
	// formats (auto, table, list, card) while leaving structured formats unchanged.
	SummaryFooter string `json:"summaryFooter,omitempty" yaml:"summaryFooter,omitempty" doc:"Summary line rendered below human output" maxLength:"512"`

	// AutoDecode controls automatic decoding of serialized scalar values (JWT, JSON, YAML, TOML)
	// in interactive mode. Valid values: "" (manual only), AutoDecodeLazy ("lazy"), AutoDecodeEager ("eager").
	AutoDecode string `json:"autoDecode,omitempty" yaml:"autoDecode,omitempty" doc:"Auto-decode mode for serialized scalars: lazy or eager" example:"lazy" maxLength:"10"`
}

// NewOutputOptions creates a new OutputOptions with default settings.
func NewOutputOptions(ioStreams *terminal.IOStreams) *OutputOptions {
	return &OutputOptions{
		IOStreams:   ioStreams,
		Format:      OutputFormatAuto,
		PrettyPrint: true,
	}
}

// OutputOption is a functional option for configuring OutputOptions.
type OutputOption func(*OutputOptions)

// WithOutputFormat sets the output format.
func WithOutputFormat(format OutputFormat) OutputOption {
	return func(o *OutputOptions) { o.Format = format }
}

// WithFormatExplicit marks the format as explicitly set by the user.
func WithFormatExplicit(explicit bool) OutputOption {
	return func(o *OutputOptions) { o.FormatExplicit = explicit }
}

// WithOutputFormatString sets the output format from a string.
func WithOutputFormatString(format string) OutputOption {
	return func(o *OutputOptions) {
		if f, ok := ParseOutputFormat(format); ok {
			o.Format = f
		}
	}
}

// WithOutputInteractive enables interactive TUI mode.
func WithOutputInteractive(interactive bool) OutputOption {
	return func(o *OutputOptions) { o.Interactive = interactive }
}

// WithOutputExpression sets a CEL expression to filter/transform output.
func WithOutputExpression(expr string) OutputOption {
	return func(o *OutputOptions) { o.Expression = expr }
}

// WithOutputNoColor disables colored output.
func WithOutputNoColor(noColor bool) OutputOption {
	return func(o *OutputOptions) { o.NoColor = noColor }
}

// WithOutputAppName sets the application name for TUI title.
func WithOutputAppName(name string) OutputOption {
	return func(o *OutputOptions) { o.AppName = name }
}

// WithOutputHelp sets custom help text for interactive mode.
func WithOutputHelp(title string, lines []string) OutputOption {
	return func(o *OutputOptions) {
		o.HelpTitle = title
		o.HelpLines = lines
	}
}

// WithOutputTheme sets the color theme for TUI.
func WithOutputTheme(theme string) OutputOption {
	return func(o *OutputOptions) { o.Theme = theme }
}

// WithOutputPrettyPrint enables or disables indented JSON output.
func WithOutputPrettyPrint(pretty bool) OutputOption {
	return func(o *OutputOptions) { o.PrettyPrint = pretty }
}

// WithOutputContext sets the context for CEL expression evaluation.
// This enables context-dependent features like debug.out when Writer is in context.
func WithOutputContext(ctx context.Context) OutputOption {
	return func(o *OutputOptions) { o.Ctx = ctx }
}

// WithOutputColumnOrder sets the preferred column order for table rendering.
func WithOutputColumnOrder(order []string) OutputOption {
	return func(o *OutputOptions) { o.ColumnOrder = order }
}

// WithOutputColumnHints sets per-column display hints (header rename, max width, alignment, visibility).
// For a declarative alternative, use WithOutputSchemaJSON.
func WithOutputColumnHints(hints map[string]tui.ColumnHint) OutputOption {
	return func(o *OutputOptions) { o.ColumnHints = hints }
}

// WithOutputSchemaJSON sets a JSON Schema document used to derive column display hints.
// The schema is parsed via tui.ParseSchema. Any ColumnHints set directly take
// precedence over schema-derived hints on a per-key basis.
func WithOutputSchemaJSON(schema []byte) OutputOption {
	return func(o *OutputOptions) { o.SchemaJSON = schema }
}

// WithOutputDisplaySchemaJSON sets a JSON Schema document with x-kvx-* vendor extensions
// that control the interactive TUI's card-list and detail view rendering.
// The schema is parsed via tui.ParseSchemaWithDisplay. Column hints derived from
// the schema are merged with any programmatic ColumnHints (programmatic take precedence).
func WithOutputDisplaySchemaJSON(schema []byte) OutputOption {
	return func(o *OutputOptions) { o.DisplaySchemaJSON = schema }
}

// WithOutputDisplaySchema sets a pre-parsed or programmatically constructed kvx DisplaySchema.
func WithOutputDisplaySchema(schema *tui.DisplaySchema) OutputOption {
	return func(o *OutputOptions) { o.DisplaySchema = schema }
}

// WithOutputDimensions sets explicit terminal dimensions for rendering and snapshots.
func WithOutputDimensions(width, height int) OutputOption {
	return func(o *OutputOptions) {
		o.Width = width
		o.Height = height
	}
}

// WithOutputSplitPreview configures interactive split-preview mode ("auto", "always", "off").
func WithOutputSplitPreview(mode string) OutputOption {
	return func(o *OutputOptions) { o.SplitPreview = mode }
}

// WithOutputSplitRatio configures the left-pane width fraction for split preview (0.2..0.8).
func WithOutputSplitRatio(ratio float64) OutputOption {
	return func(o *OutputOptions) { o.SplitRatio = ratio }
}

// WithOutputOnFormSubmit configures the submit callback for interactive x-kvx-form views.
func WithOutputOnFormSubmit(fn tui.FormSubmitFunc) OutputOption {
	return func(o *OutputOptions) { o.OnFormSubmit = fn }
}

// WithOutputOnFormPreview configures the preview callback for interactive x-kvx-form views.
func WithOutputOnFormPreview(fn tui.FormPreviewFunc) OutputOption {
	return func(o *OutputOptions) { o.OnFormPreview = fn }
}

// WithOutputUpdates configures a live update channel for interactive TUI streaming.
func WithOutputUpdates(ch <-chan any) OutputOption {
	return func(o *OutputOptions) { o.Updates = ch }
}

// WithOutputStartKeys sets scripted startup keystrokes for interactive snapshot tests.
func WithOutputStartKeys(keys []string) OutputOption {
	return func(o *OutputOptions) { o.StartKeys = keys }
}

// WithOutputColumnarMode controls when arrays of objects render as multi-column tables.
// Valid values: tui.ColumnarModeAuto ("auto"), tui.ColumnarModeAlways ("always"),
// tui.ColumnarModeNever ("never"). Use "always" when data is intentionally multi-column
// regardless of key homogeneity.
func WithOutputColumnarMode(mode string) OutputOption {
	return func(o *OutputOptions) { o.ColumnarMode = mode }
}

// WithOutputArrayStyle sets the array index display style for list and table rendering.
// Valid values: "index" (default), "numbered", "bullet", "none".
func WithOutputArrayStyle(style string) OutputOption {
	return func(o *OutputOptions) { o.ArrayStyle = style }
}

// WithOutputGroupBy partitions table and list rows into labeled sections by field.
func WithOutputGroupBy(field string) OutputOption {
	return func(o *OutputOptions) { o.GroupBy = field }
}

// WithOutputSummaryFooter sets an optional one-line summary rendered below human
// output formats (auto, table, list, card) without affecting structured formats.
func WithOutputSummaryFooter(summary string) OutputOption {
	return func(o *OutputOptions) { o.SummaryFooter = summary }
}

// WithOutputAutoDecode sets the auto-decode mode for serialized scalars (JWT, JSON, YAML, TOML)
// in interactive mode. Valid values: "" (manual only), AutoDecodeLazy ("lazy"),
// AutoDecodeEager ("eager").
func WithOutputAutoDecode(mode string) OutputOption {
	return func(o *OutputOptions) { o.AutoDecode = mode }
}

// WithOutputWriter sets the CLI writer used by context-aware CEL functions such as debug.out.
func WithOutputWriter(w *writer.Writer) OutputOption {
	return func(o *OutputOptions) { o.Writer = w }
}

// WithIOStreams sets the IOStreams for output.
func WithIOStreams(ioStreams *terminal.IOStreams) OutputOption {
	return func(o *OutputOptions) { o.IOStreams = ioStreams }
}

// Snapshot renders a non-interactive snapshot of the TUI and returns it as a string.
// This produces the same visual output as interactive mode but without blocking for input,
// making it suitable for golden file tests and non-TTY environments.
func (o *OutputOptions) Snapshot(data any) (string, error) {
	kvxOpts := o.buildViewerOptions()
	return Snapshot(data, kvxOpts...)
}

// Write outputs data in the configured format with kvx support.
// It handles automatic fallback to plain text when output is piped,
// CEL expression filtering, and interactive TUI mode.
func (o *OutputOptions) Write(data any) error {
	// Quiet mode: no output
	if o.Format == OutputFormatQuiet {
		return nil
	}

	// Test generation is handled at the command level before reaching kvx.
	// If it reaches here, the command does not implement test output support.
	if o.Format == OutputFormatTest {
		return fmt.Errorf("output format %q is not supported by this command; supported formats: %s", OutputFormatTest, strings.Join(BaseOutputFormats(), ", "))
	}

	// Guard against nil IOStreams/Out from direct embedder or test calls.
	if o.IOStreams == nil || o.IOStreams.Out == nil {
		if o.Interactive {
			return fmt.Errorf("interactive mode requires a terminal; use -o json or -o yaml for piped output")
		}
		return nil
	}

	// Text format: plain ASCII table, works in any context.
	if o.Format == OutputFormatText {
		return o.writeText(data)
	}

	// Determine if we should use kvx visual output
	useKvx := IsKvxFormat(o.Format) || o.Interactive

	// Scalar values (strings, numbers, bools) and simple scalar slices render
	// as plain text lines without borders or headers. Exclude tree, card, graph,
	// interactive, and filtered invocations so writeKvx applies structured layout,
	// TUI, and filters.
	if useKvx && o.Format != OutputFormatTree && o.Format != OutputFormatCard && o.Format != OutputFormatGraph && !o.Interactive && len(o.Where) == 0 && o.Expression == "" {
		if val, ok := scalarValue(data); ok {
			fmt.Fprintln(o.IOStreams.Out, val)
			return nil
		}
		if elems, ok := scalarSliceElements(data); ok {
			for _, elem := range elems {
				fmt.Fprintln(o.IOStreams.Out, elem)
			}
			return nil
		}
	}

	if useKvx {
		return o.writeKvx(data)
	}

	// Mermaid produces plain text via the kvx renderer (not JSON/YAML serialization),
	// so route it to writeKvx even though IsStructuredFormat reports true.
	if o.Format == OutputFormatMermaid {
		return o.writeKvx(data)
	}

	// For structured formats (json/yaml), apply expression filter if provided
	return o.writeStructured(data)
}

// writeKvx handles table and interactive output using kvx.
func (o *OutputOptions) writeKvx(data any) error {
	// Tree, mermaid, card, and graph are static formats that render regardless of TTY
	// when not in interactive mode. Interactive mode and table/list/auto require a terminal.
	isTTYRequired := o.Interactive || (o.Format != OutputFormatTree && o.Format != OutputFormatMermaid && o.Format != OutputFormatCard && o.Format != OutputFormatGraph)

	// Check terminal requirement for table/interactive output
	if isTTYRequired && !IsTerminal(o.IOStreams.Out) {
		// Interactive mode always requires a terminal.
		if o.Interactive {
			return fmt.Errorf("interactive mode requires a terminal; use -o json or -o yaml for piped output")
		}
		// Fall back to plain text / non-TTY rendering when piped.
		// This preserves human-readable output when piping instead of
		// silently switching to JSON.
		return o.writeText(data)
	}

	// Build kvx options
	kvxOpts := o.buildViewerOptions()
	kvxOpts = append(kvxOpts,
		WithIO(o.IOStreams.In, o.IOStreams.Out),
		WithInteractive(o.Interactive),
	)

	// Pass layout based on output format
	switch o.Format {
	case OutputFormatList:
		kvxOpts = append(kvxOpts, WithLayout("list"))
	case OutputFormatTable:
		kvxOpts = append(kvxOpts, WithLayout("table"))
	case OutputFormatCard:
		kvxOpts = append(kvxOpts, WithLayout("card"))
	case OutputFormatTree:
		kvxOpts = append(kvxOpts, WithLayout("tree"))
	case OutputFormatGraph:
		kvxOpts = append(kvxOpts, WithLayout("graph"))
	case OutputFormatMermaid:
		kvxOpts = append(kvxOpts, WithLayout("mermaid"))
	case OutputFormatAuto, OutputFormatJSON, OutputFormatYAML, OutputFormatCSV, OutputFormatTOML, OutputFormatQuiet, OutputFormatTest, OutputFormatText:
		// Auto and empty use default layout (auto).
		// Structured formats (JSON/YAML/CSV/TOML), Quiet, and Test are handled
		// upstream and should not reach here, but are listed for exhaustiveness.
	}

	return View(data, kvxOpts...)
}

// buildViewerOptions converts OutputOptions fields into viewer Option slice.
// This is shared between writeKvx and Snapshot to avoid duplication.
func (o *OutputOptions) buildViewerOptions() []Option {
	kvxOpts := []Option{
		WithNoColor(o.NoColor),
	}

	// Pass context and writer for CEL expression evaluation (enables debug.out, etc.)
	if o.Ctx != nil {
		kvxOpts = append(kvxOpts, WithContext(o.Ctx))
	}
	w := o.Writer
	if w == nil && o.Ctx != nil {
		w = writer.FromContext(o.Ctx)
	}
	if w != nil {
		kvxOpts = append(kvxOpts, WithWriter(w))
	}

	if o.Expression != "" {
		kvxOpts = append(kvxOpts, WithExpression(o.Expression))
	}
	if o.Where != "" {
		kvxOpts = append(kvxOpts, WithWhere(o.Where))
	}
	if o.AppName != "" {
		kvxOpts = append(kvxOpts, WithAppName(o.AppName))
	}
	if o.HelpTitle != "" || len(o.HelpLines) > 0 {
		kvxOpts = append(kvxOpts, WithHelp(o.HelpTitle, o.HelpLines))
	}
	if o.Theme != "" {
		kvxOpts = append(kvxOpts, WithTheme(o.Theme))
	}
	if len(o.ColumnOrder) > 0 {
		kvxOpts = append(kvxOpts, WithColumnOrder(o.ColumnOrder))
	}
	if len(o.ColumnHints) > 0 {
		kvxOpts = append(kvxOpts, WithColumnHints(o.ColumnHints))
	}
	if len(o.SchemaJSON) > 0 {
		kvxOpts = append(kvxOpts, WithSchemaJSON(o.SchemaJSON))
	}
	if len(o.DisplaySchemaJSON) > 0 {
		kvxOpts = append(kvxOpts, WithDisplaySchemaJSON(o.DisplaySchemaJSON))
	}
	if o.DisplaySchema != nil {
		kvxOpts = append(kvxOpts, WithDisplaySchema(o.DisplaySchema))
	}
	if o.Width > 0 || o.Height > 0 {
		kvxOpts = append(kvxOpts, WithDimensions(o.Width, o.Height))
	}
	if o.SplitPreview != "" {
		kvxOpts = append(kvxOpts, WithSplitPreview(o.SplitPreview))
	}
	if o.SplitRatio > 0 {
		kvxOpts = append(kvxOpts, WithSplitRatio(o.SplitRatio))
	}
	if o.OnFormSubmit != nil {
		kvxOpts = append(kvxOpts, WithOnFormSubmit(o.OnFormSubmit))
	}
	if o.OnFormPreview != nil {
		kvxOpts = append(kvxOpts, WithOnFormPreview(o.OnFormPreview))
	}
	if o.Updates != nil {
		kvxOpts = append(kvxOpts, WithUpdates(o.Updates))
	}
	if len(o.StartKeys) > 0 {
		kvxOpts = append(kvxOpts, WithStartKeys(o.StartKeys))
	}
	if o.ColumnarMode != "" {
		kvxOpts = append(kvxOpts, WithColumnarMode(o.ColumnarMode))
	}
	if o.ArrayStyle != "" {
		kvxOpts = append(kvxOpts, WithArrayStyle(o.ArrayStyle))
	}
	if o.GroupBy != "" {
		kvxOpts = append(kvxOpts, WithGroupBy(o.GroupBy))
	}
	if o.SummaryFooter != "" {
		kvxOpts = append(kvxOpts, WithSummaryFooter(o.SummaryFooter))
	}
	if o.AutoDecode != "" {
		kvxOpts = append(kvxOpts, WithAutoDecode(o.AutoDecode))
	}

	return kvxOpts
}

// FilterSliceWhere filters a typed slice using a per-item CEL boolean expression
// evaluated against project(item) (or item directly when project is nil),
// preserving original element types for callers that wrap list results in a
// summary envelope before rendering.
func FilterSliceWhere[T any](where string, items []T, project func(T) any) ([]T, error) {
	if where == "" {
		return items, nil
	}
	engine, err := core.New()
	if err != nil {
		return nil, fmt.Errorf("failed to create CEL engine for where filter: %w", err)
	}
	if len(items) == 0 {
		if _, filterErr := engine.FilterWhere(where, []any{}); filterErr != nil {
			return nil, fmt.Errorf("where filter failed: %w", filterErr)
		}
		return []T{}, nil
	}
	matched := make([]T, 0, len(items))
	for _, item := range items {
		var candidate any = item
		if project != nil {
			candidate = project(item)
		}
		res, filterErr := engine.FilterWhere(where, []any{candidate})
		if filterErr != nil {
			return nil, fmt.Errorf("where filter failed: %w", filterErr)
		}
		if slice, ok := res.([]any); ok && len(slice) == 1 {
			matched = append(matched, item)
		}
	}
	return matched, nil
}

// applyWhereFilter applies a per-item CEL boolean filter to list data via kvx's
// Engine.FilterWhere. Typed Go struct slices are normalized using their json
// and yaml struct tags, zero-match results produce a non-nil empty slice ([] in
// JSON/YAML), and non-list inputs (maps, structs, scalars, []byte, nil) return
// the original data unchanged when Engine.FilterWhere reports core.ErrNotList.
func applyWhereFilter(where string, data any) (any, error) {
	if where == "" {
		return data, nil
	}
	engine, err := core.New()
	if err != nil {
		return nil, fmt.Errorf("failed to create CEL engine for where filter: %w", err)
	}
	filtered, err := engine.FilterWhere(where, data)
	if err != nil {
		if errors.Is(err, core.ErrNotList) {
			return data, nil
		}
		return nil, fmt.Errorf("where filter failed: %w", err)
	}
	return filtered, nil
}

// writeStructured handles JSON/YAML output with optional expression and where filtering.
func (o *OutputOptions) writeStructured(data any) error {
	outputData := data

	// Apply per-item Where filter before expression/serialization
	var err error
	outputData, err = applyWhereFilter(o.Where, outputData)
	if err != nil {
		return err
	}

	// Apply expression filter if provided
	if o.Expression != "" {
		outputData, err = normalizeForStructured(outputData)
		if err != nil {
			return fmt.Errorf("failed to normalize data for expression evaluation: %w", err)
		}
		// Use context from options, or fall back to Background
		ctx := o.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		outputData, err = EvaluateExpression(ctx, o.Expression, outputData)
		if err != nil {
			return fmt.Errorf("expression evaluation failed: %w", err)
		}
	}

	// Print scalar values as plain text for non-structured formats.
	// Structured formats (JSON, YAML, CSV, TOML) must go through their
	// serializers so values are encoded correctly (e.g. quoted strings in JSON).
	if val, ok := scalarValue(outputData); ok && !IsStructuredFormat(o.Format) {
		fmt.Fprintln(o.IOStreams.Out, val)
		return nil
	}

	switch o.Format {
	case OutputFormatJSON:
		return o.writeJSON(outputData)
	case OutputFormatYAML:
		return o.writeYAML(outputData)
	case OutputFormatCSV:
		outputData, err = normalizeForStructured(outputData)
		if err != nil {
			return fmt.Errorf("failed to normalize data for CSV output: %w", err)
		}
		return o.writeCSV(outputData)
	case OutputFormatTOML:
		outputData, err = normalizeForStructured(outputData)
		if err != nil {
			return fmt.Errorf("failed to normalize data for TOML output: %w", err)
		}
		return o.writeTOML(outputData)
	case OutputFormatTable, OutputFormatAuto, OutputFormatList, OutputFormatCard, OutputFormatTree, OutputFormatGraph, OutputFormatMermaid, OutputFormatText, OutputFormatQuiet, OutputFormatTest:
		// These formats are handled upstream (writeKvx or command-level test generation),
		// and should not reach writeStructured.
		return fmt.Errorf("unexpected output format in writeStructured: %s", o.Format)
	default:
		return fmt.Errorf("unsupported output format: %s", o.Format)
	}
}

// writeJSON writes data as JSON.
func (o *OutputOptions) writeJSON(data any) error {
	var jsonData []byte
	var err error

	if o.PrettyPrint {
		jsonData, err = json.MarshalIndent(data, "", "  ")
	} else {
		jsonData, err = json.Marshal(data)
	}
	if err != nil {
		return fmt.Errorf("failed to marshal JSON: %w", err)
	}

	fmt.Fprintln(o.IOStreams.Out, string(jsonData))
	return nil
}

// writeText renders data as a plain ASCII table without borders or colors.
// This format works in any context (TTY and non-TTY) and is used as the
// fallback when table/auto formats are piped to a non-terminal.
func (o *OutputOptions) writeText(data any) error {
	// Normalize structs to map[string]any so dominantArray and tui.RenderTable
	// can decompose the data. Without this, structs render as a single opaque
	// value in a "(value) | {json}" row.
	outputData, err := normalizeForText(data)
	if err != nil {
		return fmt.Errorf("failed to normalize data for text output: %w", err)
	}

	// Apply per-item Where filter
	outputData, err = applyWhereFilter(o.Where, outputData)
	if err != nil {
		return err
	}

	// Apply expression filter if provided
	if o.Expression != "" {
		ctx := o.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		outputData, err = EvaluateExpression(ctx, o.Expression, outputData)
		if err != nil {
			return fmt.Errorf("expression evaluation failed: %w", err)
		}
	}

	// Scalar values and simple scalar slices render as plain text lines without
	// borders or synthetic table headers.
	if val, ok := scalarValue(outputData); ok {
		fmt.Fprintln(o.IOStreams.Out, val)
		return nil
	}
	if elems, ok := scalarSliceElements(outputData); ok {
		for _, elem := range elems {
			fmt.Fprintln(o.IOStreams.Out, elem)
		}
		return nil
	}

	var ds *tui.DisplaySchema
	var hints map[string]tui.ColumnHint
	groupBy := ""
	summaryFooter := ""
	if o.Expression == "" {
		ds = o.DisplaySchema
		if ds == nil {
			ds = resolveDisplaySchema(o.DisplaySchemaJSON)
		}
		hints = resolveEffectiveColumnHints(o.SchemaJSON, o.DisplaySchemaJSON, o.ColumnHints)
		groupBy = o.GroupBy
		summaryFooter = o.SummaryFooter
	} else {
		hints = resolveColumnHints(o.SchemaJSON, o.ColumnHints)
	}
	piped := !IsTerminal(o.IOStreams.Out)

	// In auto mode, honor x-kvx-plan and x-kvx-detail schemas so piped/non-TTY
	// output renders the same structured plan or detail card (without ANSI color
	// or box walls) rather than collapsing via dominantArray into a raw table.
	// Guard ds.Detail with ds.List == nil so array schemas (which include
	// x-kvx-detail for -i item drill-down) never trigger single-object cards.
	if IsAutoFormat(o.Format) && ds != nil {
		if ds.Plan != nil {
			tuiLifecycleMu.Lock()
			planOut := tui.Render(outputData, tui.FormatAuto, tui.TableOptions{
				Width:         o.terminalWidth(),
				NoColor:       true,
				Bordered:      false,
				Borderless:    true,
				AppName:       o.AppName,
				ColumnHints:   hints,
				Schema:        ds,
				SummaryFooter: summaryFooter,
			})
			tuiLifecycleMu.Unlock()
			if piped {
				planOut = strings.ReplaceAll(planOut, "─", "-")
			}
			fmt.Fprint(o.IOStreams.Out, planOut)
			return nil
		}
		if ds.Detail != nil && ds.List == nil {
			if _, isMap := outputData.(map[string]any); isMap {
				tuiLifecycleMu.Lock()
				cardOut := tui.RenderCard(outputData, tui.TableOptions{
					Width:         o.terminalWidth(),
					NoColor:       true,
					Borderless:    true,
					AppName:       o.AppName,
					ColumnHints:   hints,
					Schema:        ds,
					SummaryFooter: summaryFooter,
				})
				tuiLifecycleMu.Unlock()
				if piped {
					cardOut = strings.ReplaceAll(cardOut, "─", "-")
				}
				fmt.Fprint(o.IOStreams.Out, cardOut)
				return nil
			}
		}
	}

	// When data is a map wrapping a single array of objects (common CLI
	// pattern, e.g. {"file":"x","findings":[...],"errorCount":2}), render
	// summary scalars as a header line and the array as a columnar table.
	if arr, summary, found := dominantArray(outputData); found {
		if len(summary) > 0 {
			writeSummaryLine(o.IOStreams.Out, summary)
		}
		outputData = arr
	}

	// When there are many columns relative to the available width, a table
	// becomes unreadable because each column gets only a few characters.
	// Detect this and fall back to a vertical list layout.
	// Also fall back when output is piped and data contains nested
	// objects/arrays, because the columnar renderer serializes them as
	// truncated one-line JSON which is unusable in scripts.
	if cols := countVisibleDataColumns(outputData, hints); cols > 0 {
		width := o.terminalWidth()
		if o.ColumnarMode != tui.ColumnarModeAlways && (width/(cols+1) < minColumnWidth || (piped && hasVisibleNestedValues(outputData, hints))) {
			listGroupBy := groupBy
			if listGroupBy == "" && ds != nil {
				listGroupBy = ds.EffectiveGroupBy()
			}
			listSummaryFooter := summaryFooter
			if listSummaryFooter == "" && ds != nil {
				listSummaryFooter = ds.SummaryFooter
			}
			tuiLifecycleMu.Lock()
			output := tui.RenderList(outputData, tui.ListOptions{
				NoColor:       true,
				ArrayStyle:    o.ArrayStyle,
				ColumnOrder:   o.ColumnOrder,
				ColumnHints:   hints,
				HiddenColumns: hiddenColumnsFromHints(hints),
				GroupByField:  listGroupBy,
				SummaryFooter: listSummaryFooter,
				Width:         width,
			})
			tuiLifecycleMu.Unlock()
			fmt.Fprint(o.IOStreams.Out, output)
			return nil
		}
	}

	// When ColumnarModeAlways is set, normalize heterogeneous map arrays so
	// all elements share the same key set. Without this, kvx's homogeneity
	// check fails and falls back to KEY/VALUE rendering.
	if o.ColumnarMode == tui.ColumnarModeAlways {
		outputData = normalizeSliceKeys(outputData)
	}

	tuiLifecycleMu.Lock()
	output := tui.RenderTable(outputData, tui.TableOptions{
		Bordered:      false,
		NoColor:       true,
		Width:         o.Width,
		ColumnOrder:   o.ColumnOrder,
		ColumnHints:   hints,
		ColumnarMode:  o.ColumnarMode,
		ArrayStyle:    o.ArrayStyle,
		HiddenColumns: hiddenColumnsFromHints(hints),
		Schema:        ds,
		GroupByField:  groupBy,
		SummaryFooter: summaryFooter,
	})
	tuiLifecycleMu.Unlock()

	// When piped on Windows the console defaults to OEM/CP437 encoding,
	// which garbles UTF-8 box-drawing characters (e.g., ─ → ΓöÇ).
	// Replace them with ASCII dashes so piped output is always readable.
	if piped {
		output = strings.ReplaceAll(output, "─", "-")
	}

	fmt.Fprint(o.IOStreams.Out, output)
	return nil
}

// normalizeForText converts structs and slices of structs to map[string]any
// (or []any) via a JSON round-trip. This ensures tui.RenderTable and
// dominantArray can inspect the data structure. Values that are already
// maps, slices, or scalars pass through unchanged.
func normalizeForText(data any) (any, error) {
	if data == nil {
		return data, nil
	}
	// Fast path: already a native type that tui.RenderTable handles.
	switch data.(type) {
	case map[string]any, []any, string, bool, float64, int:
		return data, nil
	}
	// Struct or other type: round-trip through JSON.
	return StructToMap(data)
}

// normalizeForStructured converts Go structs and typed struct slices into
// generic JSON-tag-aligned map/slice values so CEL expressions, CSV headers,
// and TOML serialization honor json tags and omitempty rules while preserving
// original numeric kinds (float32/float64 as float64, int/int64 as int64).
func normalizeForStructured(data any) (any, error) {
	if isAlreadyNormalized(data) {
		return data, nil
	}
	b, err := json.Marshal(data)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal to JSON: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var result any
	if err := dec.Decode(&result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal from JSON: %w", err)
	}
	return convertJSONNumbersWithTypes(result, reflect.ValueOf(data)), nil
}

func isAlreadyNormalized(v any) bool {
	switch val := v.(type) {
	case nil, string, bool, float64, int, int64:
		return true
	case map[string]any:
		for _, elem := range val {
			if !isAlreadyNormalized(elem) {
				return false
			}
		}
		return true
	case []map[string]any:
		for _, m := range val {
			if !isAlreadyNormalized(m) {
				return false
			}
		}
		return true
	case []any:
		for _, elem := range val {
			if !isAlreadyNormalized(elem) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func unwrapReflectValue(v reflect.Value) reflect.Value {
	for v.IsValid() && (v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface) {
		if v.IsNil() {
			return reflect.Value{}
		}
		v = v.Elem()
	}
	return v
}

func convertJSONNumbersWithTypes(v any, orig reflect.Value) any {
	orig = unwrapReflectValue(orig)

	switch val := v.(type) {
	case json.Number:
		return convertSingleJSONNumber(val, orig)
	case map[string]any:
		for k, elem := range val {
			var childOrig reflect.Value
			if orig.IsValid() {
				switch orig.Kind() { //nolint:exhaustive // only struct and map containers hold keyed children
				case reflect.Struct:
					childOrig = structFieldByJSONKey(orig, k)
				case reflect.Map:
					if orig.Type().Key().Kind() == reflect.String {
						mk := reflect.ValueOf(k).Convert(orig.Type().Key())
						childOrig = orig.MapIndex(mk)
					}
					if !childOrig.IsValid() && orig.Type().Elem().Kind() != reflect.Interface {
						childOrig = reflect.Zero(orig.Type().Elem())
					}
				}
			}
			val[k] = convertJSONNumbersWithTypes(elem, childOrig)
		}
		return val
	case []any:
		for i, elem := range val {
			var childOrig reflect.Value
			if orig.IsValid() && (orig.Kind() == reflect.Slice || orig.Kind() == reflect.Array) {
				if i < orig.Len() {
					childOrig = orig.Index(i)
				} else if orig.Type().Elem().Kind() != reflect.Interface {
					childOrig = reflect.Zero(orig.Type().Elem())
				}
			}
			val[i] = convertJSONNumbersWithTypes(elem, childOrig)
		}
		return val
	default:
		return v
	}
}

func convertSingleJSONNumber(val json.Number, orig reflect.Value) any {
	if orig.IsValid() {
		switch orig.Kind() { //nolint:exhaustive // only numeric kinds are relevant for json.Number conversion
		case reflect.Float32, reflect.Float64:
			if f, err := val.Float64(); err == nil {
				return f
			}
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			if i, err := val.Int64(); err == nil {
				return i
			}
		case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
			if i, err := val.Int64(); err == nil {
				return i
			}
			if u, err := strconv.ParseUint(val.String(), 10, 64); err == nil {
				return u
			}
		}
	}
	raw := val.String()
	if strings.ContainsAny(raw, ".eE") {
		if f, err := val.Float64(); err == nil {
			return f
		}
	}
	if i, err := val.Int64(); err == nil {
		return i
	}
	if f, err := val.Float64(); err == nil {
		return f
	}
	return raw
}

func structFieldByJSONKey(v reflect.Value, key string) reflect.Value {
	type fieldCandidate struct {
		val    reflect.Value
		tagged bool
	}

	current := []reflect.Value{v}
	visitedDepth := make(map[reflect.Type]int)

	for depth := 0; len(current) > 0; depth++ {
		var matches []fieldCandidate
		var next []reflect.Value

		for _, node := range current {
			node = unwrapReflectValue(node)
			if !node.IsValid() || node.Kind() != reflect.Struct {
				continue
			}
			t := node.Type()
			if prevDepth, seen := visitedDepth[t]; seen && prevDepth < depth {
				continue
			}
			visitedDepth[t] = depth

			for i := range t.NumField() {
				sf := t.Field(i)
				tag := sf.Tag.Get("json")
				if tag == "-" {
					continue
				}
				name, _, _ := strings.Cut(tag, ",")
				tagged := name != ""

				if sf.Anonymous && !tagged {
					fv := unwrapReflectValue(node.Field(i))
					if fv.IsValid() && fv.Kind() == reflect.Struct {
						next = append(next, fv)
						continue
					}
					if !sf.IsExported() {
						continue
					}
				} else if !sf.IsExported() {
					continue
				}

				if !tagged {
					name = sf.Name
				}
				if name == key {
					matches = append(matches, fieldCandidate{
						val:    node.Field(i),
						tagged: tagged,
					})
				}
			}
		}

		if len(matches) > 0 {
			var taggedMatches []fieldCandidate
			for _, m := range matches {
				if m.tagged {
					taggedMatches = append(taggedMatches, m)
				}
			}
			if len(taggedMatches) > 0 {
				matches = taggedMatches
			}
			if len(matches) == 1 {
				return matches[0].val
			}
			return reflect.Value{}
		}

		current = next
	}

	return reflect.Value{}
}

// normalizeSliceKeys pads all maps in a []any so every map contains the
// union of all keys present across elements. Missing keys get an empty
// string default. This makes kvx's IsHomogeneousArray succeed for arrays
// where elements have slightly different key sets (e.g., auth handler
// results where only some handlers set "_expiresAtTime").
func normalizeSliceKeys(data any) any {
	arr, ok := data.([]any)
	if !ok || len(arr) < 2 {
		return data
	}

	// Collect the union of all keys across elements.
	allKeys := make(map[string]struct{})
	maps := make([]map[string]any, 0, len(arr))
	for _, elem := range arr {
		m, mOk := elem.(map[string]any)
		if !mOk {
			return data // mixed types, nothing to normalize
		}
		maps = append(maps, m)
		for k := range m {
			allKeys[k] = struct{}{}
		}
	}

	// Build new slice with copies; pad missing keys with empty string.
	result := make([]any, len(maps))
	for i, m := range maps {
		cp := make(map[string]any, len(allKeys))
		for k := range allKeys {
			if v, exists := m[k]; exists {
				cp[k] = v
			} else {
				cp[k] = ""
			}
		}
		result[i] = cp
	}

	return result
}

// writeSummaryLine prints scalar fields from a map as a single "key=value ..." line.
func writeSummaryLine(w io.Writer, summary map[string]any) {
	keys := make([]string, 0, len(summary))
	for k := range summary {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		val, ok := scalarValue(summary[k])
		if !ok {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s=%v", k, val))
	}
	if len(parts) > 0 {
		fmt.Fprintln(w, strings.Join(parts, "  "))
	}
}

// writeYAML writes data as YAML.
// yaml.Marshal natively renders strings containing real newlines as readable
// block scalars. No pre-processing is needed.
func (o *OutputOptions) writeYAML(data any) error {
	yamlData, err := yaml.Marshal(data)
	if err != nil {
		return fmt.Errorf("failed to marshal YAML: %w", err)
	}
	fmt.Fprintln(o.IOStreams.Out, string(yamlData))
	return nil
}

// WriteTo writes data to a specific writer with the configured format.
// This is useful when you need to write to a different output than the configured IOStreams.
func (o *OutputOptions) WriteTo(w io.Writer, data any) error {
	// Create a copy with the new writer
	ioStreams := &terminal.IOStreams{
		In:     o.IOStreams.In,
		Out:    w,
		ErrOut: o.IOStreams.ErrOut,
	}
	oCopy := *o
	oCopy.IOStreams = ioStreams
	return oCopy.Write(data)
}

// StructToMap converts a struct (or slice of structs) to a map[string]any
// (or []any) via a JSON round-trip. This ensures field names match JSON tags
// and the resulting value is compatible with CEL expression evaluation.
func StructToMap(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal to JSON: %w", err)
	}
	var result any
	if err := json.Unmarshal(b, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal from JSON: %w", err)
	}
	return result, nil
}

// writeTOML writes data as TOML.
func (o *OutputOptions) writeTOML(data any) error {
	tomlString, err := tui.MarshalTOML(data)
	if err != nil {
		return fmt.Errorf("failed to marshal TOML: %w", err)
	}
	fmt.Fprint(o.IOStreams.Out, tomlString)
	return nil
}

// writeCSV writes data as comma-separated values.
// For a slice of maps, column headers are derived from the union of all keys.
// For a single map, it writes a two-row CSV (header + values).
// Scalar values are written as a single cell.
func (o *OutputOptions) writeCSV(data any) error {
	w := csv.NewWriter(o.IOStreams.Out)

	var err error
	switch v := data.(type) {
	case []any:
		err = o.writeCSVSlice(w, v)
	case []map[string]any:
		items := make([]any, len(v))
		for i, m := range v {
			items[i] = m
		}
		err = o.writeCSVSlice(w, items)
	case map[string]any:
		err = o.writeCSVSlice(w, []any{v})
	default:
		// Scalar or unsupported type -- write as single value
		err = w.Write([]string{fmt.Sprintf("%v", data)})
	}

	w.Flush()

	if err != nil {
		return fmt.Errorf("failed to write CSV data: %w", err)
	}
	if fErr := w.Error(); fErr != nil {
		return fmt.Errorf("failed to flush CSV data: %w", fErr)
	}
	return nil
}

// writeCSVSlice writes a slice of items as CSV rows with a header row.
func (o *OutputOptions) writeCSVSlice(w *csv.Writer, items []any) error {
	if len(items) == 0 {
		return nil
	}

	// Check if all items are scalars (no header row needed).
	allScalar := true
	for _, item := range items {
		if _, ok := item.(map[string]any); ok {
			allScalar = false
			break
		}
	}

	if allScalar {
		for _, item := range items {
			if err := w.Write([]string{fmt.Sprintf("%v", item)}); err != nil {
				return fmt.Errorf("failed to write CSV row: %w", err)
			}
		}
		return nil
	}

	// Collect all keys across all items for consistent columns
	keySet := make(map[string]struct{})
	for _, item := range items {
		if m, ok := item.(map[string]any); ok {
			for k := range m {
				keySet[k] = struct{}{}
			}
		}
	}

	headers := make([]string, 0, len(keySet))
	for k := range keySet {
		headers = append(headers, k)
	}
	sort.Strings(headers)

	// Apply column order if configured
	if len(o.ColumnOrder) > 0 {
		headers = csvApplyColumnOrder(headers, o.ColumnOrder)
	}

	// Write header row
	if err := w.Write(headers); err != nil {
		return fmt.Errorf("failed to write CSV header: %w", err)
	}

	// Write data rows
	for _, item := range items {
		m, ok := item.(map[string]any)
		if !ok {
			// Non-map item in a mixed slice -- write as single column padded to header width
			row := make([]string, len(headers))
			row[0] = fmt.Sprintf("%v", item)
			if err := w.Write(row); err != nil {
				return fmt.Errorf("failed to write CSV row: %w", err)
			}
			continue
		}
		row := make([]string, len(headers))
		for i, h := range headers {
			if v, exists := m[h]; exists {
				row[i] = fmt.Sprintf("%v", v)
			}
		}
		if err := w.Write(row); err != nil {
			return fmt.Errorf("failed to write CSV row: %w", err)
		}
	}

	return nil
}

// csvApplyColumnOrder reorders headers based on the preferred column order.
// Fields in the order list come first; remaining fields are appended in their original order.
func csvApplyColumnOrder(headers, order []string) []string {
	orderSet := make(map[string]struct{}, len(order))
	for _, o := range order {
		orderSet[o] = struct{}{}
	}

	result := make([]string, 0, len(headers))
	// Add ordered columns first (preserving order list sequence)
	for _, o := range order {
		for _, h := range headers {
			if h == o {
				result = append(result, h)
				break
			}
		}
	}
	// Append remaining columns not in order list
	for _, h := range headers {
		if _, ok := orderSet[h]; !ok {
			result = append(result, h)
		}
	}
	return result
}

// terminalWidth returns the configured width override or detected terminal
// width, falling back to defaultTermWidth when detection fails (e.g., piped output).
func (o *OutputOptions) terminalWidth() int {
	if o.Width > 0 {
		return o.Width
	}
	if f, ok := o.IOStreams.Out.(*os.File); ok {
		fd := f.Fd()
		if fd <= uintptr(math.MaxInt) {
			if w, _, err := term.GetSize(int(fd)); err == nil && w > 0 {
				return w
			}
		}
	}
	return defaultTermWidth
}

// countDataColumns returns the number of columns that a table rendering
// would produce for the given data. It inspects the first map element in
// a slice or a single map's keys.
func countDataColumns(data any) int {
	return countVisibleDataColumns(data, nil)
}

func countVisibleDataColumns(data any, hints map[string]tui.ColumnHint) int {
	var m map[string]any
	switch v := data.(type) {
	case []any:
		if len(v) == 0 {
			return 0
		}
		first, ok := v[0].(map[string]any)
		if !ok {
			return 0
		}
		m = first
	case map[string]any:
		m = v
	default:
		return 0
	}
	if len(hints) == 0 {
		return len(m)
	}
	cols := 0
	for k := range m {
		if !hints[k].Hidden {
			cols++
		}
	}
	return cols
}

// hasNestedValues reports whether any value in the first row of data is
// itself a map or slice. Such values are serialized as truncated JSON in
// columnar tables, making piped output unusable.
func hasNestedValues(data any) bool {
	return hasVisibleNestedValues(data, nil)
}

func hasVisibleNestedValues(data any, hints map[string]tui.ColumnHint) bool {
	var row map[string]any
	switch v := data.(type) {
	case []any:
		if len(v) == 0 {
			return false
		}
		m, ok := v[0].(map[string]any)
		if !ok {
			return false
		}
		row = m
	case map[string]any:
		row = v
	default:
		return false
	}
	for k, val := range row {
		if len(hints) > 0 && hints[k].Hidden {
			continue
		}
		switch val.(type) {
		case map[string]any, []any:
			return true
		}
	}
	return false
}
