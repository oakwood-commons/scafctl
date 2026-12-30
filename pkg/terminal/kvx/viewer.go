// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package kvx provides integration with the kvx data viewer library for scafctl.
// It offers both non-interactive table output and interactive TUI modes for exploring
// structured data like resolver results and action graphs.
package kvx

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"sync"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"golang.org/x/term"
)

// Auto-decode modes for serialized scalars (JWT, JSON, YAML, TOML) in the TUI.
const (
	// AutoDecodeLazy decodes serialized scalars on demand when navigating into them.
	AutoDecodeLazy = "lazy"
	// AutoDecodeEager recursively decodes all serialized scalars at load time.
	AutoDecodeEager = "eager"
)

// RunResult reports session exit metadata from an interactive TUI run.
type RunResult = tui.RunResult

// tuiLifecycleMu serializes calls into upstream kvx's TUI config/runtime
// lifecycle (DefaultConfig, Config.Apply, Run, Render, RenderCard, RenderTable,
// RenderList, RenderGraph, RenderTree, RenderMermaid, RenderSnapshot, and
// SetExpressionProvider), which reads and writes unsynchronized package-level
// theme, menu, and expression-provider state inside kvx/internal/ui.
var tuiLifecycleMu sync.Mutex

// ViewerOptions configures the kvx viewer
type ViewerOptions struct {
	// Ctx is the context for CEL expression evaluation.
	// This enables context-dependent features like debug.out when Writer is in context.
	// If nil, context.Background() is used.
	Ctx context.Context `json:"-" yaml:"-"`

	// AppName is the application name shown in TUI (default: "scafctl")
	AppName string `json:"appName,omitempty" yaml:"appName,omitempty" doc:"Application name shown in TUI title" example:"scafctl run solution"`

	// Width is the terminal width (0 = auto-detect)
	Width int `json:"width,omitempty" yaml:"width,omitempty" doc:"Terminal width for rendering (0 = auto-detect)" example:"120" maximum:"500"`

	// Height is the terminal height (0 = auto-detect)
	Height int `json:"height,omitempty" yaml:"height,omitempty" doc:"Terminal height for rendering (0 = auto-detect)" example:"40" maximum:"200"`

	// NoColor disables colors in output
	NoColor bool `json:"noColor,omitempty" yaml:"noColor,omitempty" doc:"Disable colored output"`

	// In is the input reader (default: os.Stdin)
	In io.Reader `json:"-" yaml:"-"`

	// Out is the output writer (default: os.Stdout)
	Out io.Writer `json:"-" yaml:"-"`

	// Writer is the scafctl CLI writer for debug output (used by debug.out CEL function)
	Writer *writer.Writer `json:"-" yaml:"-"`

	// Expression is a CEL expression to filter/transform data before display
	Expression string `json:"expression,omitempty" yaml:"expression,omitempty" doc:"CEL expression to filter/transform output data" example:"_.database" maxLength:"4096"`

	// Where is a per-item CEL boolean filter applied to list data
	Where string `json:"where,omitempty" yaml:"where,omitempty" doc:"Per-item CEL filter for list data" example:"_.enabled" maxLength:"4096"`

	// Interactive enables the interactive TUI mode
	Interactive bool `json:"interactive,omitempty" yaml:"interactive,omitempty" doc:"Launch interactive TUI for data exploration"`

	// HelpTitle is a custom help title for interactive mode
	HelpTitle string `json:"helpTitle,omitempty" yaml:"helpTitle,omitempty" doc:"Custom help title for TUI" example:"Resolver Results Viewer" maxLength:"100"`

	// HelpLines are custom help text lines for interactive mode
	HelpLines []string `json:"helpLines,omitempty" yaml:"helpLines,omitempty" doc:"Custom help text lines for TUI" maxItems:"20"`

	// Theme is the color theme for interactive mode (dark, warm, cool, midnight)
	Theme string `json:"theme,omitempty" yaml:"theme,omitempty" doc:"Color theme for TUI" example:"dark" maxLength:"20"`

	// Layout controls the non-interactive rendering layout.
	// Valid values: "auto" (default - kvx decides), "table", "list", "card", "tree", "graph", "mermaid".
	Layout string `json:"layout,omitempty" yaml:"layout,omitempty" doc:"Rendering layout for non-interactive display" example:"auto" maxLength:"10"`

	// InitialExpr is an initial expression to evaluate when launching TUI
	InitialExpr string `json:"initialExpr,omitempty" yaml:"initialExpr,omitempty" doc:"Initial CEL expression to evaluate in TUI" maxLength:"4096"`

	// ColumnOrder specifies the preferred display order of columns for table rendering.
	// Fields not listed are appended in their natural order.
	ColumnOrder []string `json:"columnOrder,omitempty" yaml:"columnOrder,omitempty" doc:"Preferred column display order for table rendering"`

	// ColumnHints provides per-column display customizations (header rename, max width, alignment, visibility).
	// Use SchemaJSON for a declarative alternative derived from a JSON Schema.
	ColumnHints map[string]tui.ColumnHint `json:"-" yaml:"-" doc:"Per-column display hints"`

	// SchemaJSON is a JSON Schema document used to derive column display hints.
	// Parsed via tui.ParseSchema; any ColumnHints set directly take precedence
	// over schema-derived hints on a per-key basis. Supports title (header rename),
	// maxLength (max width), deprecated (hidden), type integer/number (right-align),
	// and required (priority boost).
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

	// SplitPreview controls interactive split-preview mode ("auto", "always", "off").
	SplitPreview string `json:"-" yaml:"-"`

	// SplitRatio controls the left-pane width fraction for split preview (0.2..0.8).
	SplitRatio float64 `json:"-" yaml:"-"`

	// OnFormSubmit is called when an interactive x-kvx-form submits.
	OnFormSubmit tui.FormSubmitFunc `json:"-" yaml:"-"`

	// OnFormPreview is called when an interactive x-kvx-form requests a preview.
	OnFormPreview tui.FormPreviewFunc `json:"-" yaml:"-"`

	// ShellDialect configures the target shell quoting dialect for x-kvx-form commands.
	ShellDialect tui.ShellDialect `json:"-" yaml:"-"`

	// Updates streams live root data updates into interactive TUI sessions.
	Updates <-chan any `json:"-" yaml:"-"`

	// StartKeys supplies scripted keystrokes for interactive tests and snapshots.
	StartKeys []string `json:"-" yaml:"-"`

	// ProgramOptions appends custom Bubble Tea program options (used by headless tests).
	ProgramOptions []tea.ProgramOption `json:"-" yaml:"-"`

	// ColumnarMode controls when arrays of objects render as multi-column tables.
	// Valid values: "auto" (default), "always", "never".
	// Use "always" when the data is intentionally multi-column regardless of key homogeneity.
	ColumnarMode string `json:"columnarMode,omitempty" yaml:"columnarMode,omitempty" doc:"Columnar rendering mode: auto, always, never" example:"always" maxLength:"10"`

	// ArrayStyle controls how array indices are displayed in list rendering.
	// Valid values: "index" (default), "numbered", "bullet", "none".
	ArrayStyle string `json:"arrayStyle,omitempty" yaml:"arrayStyle,omitempty" doc:"Array index style for list rendering: index, numbered, bullet, none" example:"bullet" maxLength:"10"`

	// GroupBy partitions table/list rows into labeled sections by this field name.
	GroupBy string `json:"groupBy,omitempty" yaml:"groupBy,omitempty" doc:"Field name to group table/list rows by" example:"category" maxLength:"64"`

	// SummaryFooter is an optional one-line summary rendered below human output.
	SummaryFooter string `json:"summaryFooter,omitempty" yaml:"summaryFooter,omitempty" doc:"Summary line rendered below human output" maxLength:"512"`

	// AutoDecode controls automatic decoding of serialized scalar values (JWT, JSON, YAML, TOML)
	// in interactive mode. Valid values: "" (manual only), AutoDecodeLazy ("lazy"), AutoDecodeEager ("eager").
	AutoDecode string `json:"autoDecode,omitempty" yaml:"autoDecode,omitempty" doc:"Auto-decode mode for serialized scalars: lazy or eager" example:"lazy" maxLength:"10"`

	// OmitEmpty suppresses nil, empty string, and empty map/slice entries when
	// rendering trees and vertical lists.
	OmitEmpty bool `json:"omitEmpty,omitempty" yaml:"omitEmpty,omitempty" doc:"Suppress empty fields when rendering trees and lists"`
}

// DefaultViewerOptions returns sensible defaults.
func DefaultViewerOptions() *ViewerOptions {
	return &ViewerOptions{
		AppName: settings.CliBinaryName,
		In:      os.Stdin,
		Out:     os.Stdout,
	}
}

// Option is a functional option for configuring the viewer
type Option func(*ViewerOptions)

// WithAppName sets the application name shown in TUI
func WithAppName(name string) Option {
	return func(o *ViewerOptions) { o.AppName = name }
}

// WithDimensions sets the terminal dimensions
func WithDimensions(width, height int) Option {
	return func(o *ViewerOptions) {
		o.Width = width
		o.Height = height
	}
}

// WithNoColor disables colors in output
func WithNoColor(noColor bool) Option {
	return func(o *ViewerOptions) { o.NoColor = noColor }
}

// WithIO sets custom input/output streams
func WithIO(in io.Reader, out io.Writer) Option {
	return func(o *ViewerOptions) {
		o.In = in
		o.Out = out
	}
}

// WithWriter sets the CLI writer used by context-aware CEL functions such as debug.out.
func WithWriter(w *writer.Writer) Option {
	return func(o *ViewerOptions) { o.Writer = w }
}

// WithExpression sets a CEL expression to filter/transform data
func WithExpression(expr string) Option {
	return func(o *ViewerOptions) { o.Expression = expr }
}

// WithInteractive enables interactive TUI mode
func WithInteractive(interactive bool) Option {
	return func(o *ViewerOptions) { o.Interactive = interactive }
}

// WithHelp sets custom help text for interactive mode
func WithHelp(title string, lines []string) Option {
	return func(o *ViewerOptions) {
		o.HelpTitle = title
		o.HelpLines = lines
	}
}

// WithTheme sets the color theme for TUI
func WithTheme(theme string) Option {
	return func(o *ViewerOptions) { o.Theme = theme }
}

// WithLayout sets the rendering layout for non-interactive display.
// Valid values: "auto" (default), "table", "list", "card", "tree", "graph", "mermaid".
func WithLayout(layout string) Option {
	return func(o *ViewerOptions) { o.Layout = layout }
}

// WithWhere sets a per-item CEL boolean filter for list data.
func WithWhere(where string) Option {
	return func(o *ViewerOptions) { o.Where = where }
}

// WithInitialExpr sets an initial expression for TUI
func WithInitialExpr(expr string) Option {
	return func(o *ViewerOptions) { o.InitialExpr = expr }
}

// WithColumnOrder sets the preferred column order for table rendering.
func WithColumnOrder(order []string) Option {
	return func(o *ViewerOptions) { o.ColumnOrder = order }
}

// WithColumnHints sets per-column display hints (header rename, max width, alignment, visibility).
// For a declarative alternative, use WithSchemaJSON.
func WithColumnHints(hints map[string]tui.ColumnHint) Option {
	return func(o *ViewerOptions) { o.ColumnHints = hints }
}

// WithSchemaJSON sets a JSON Schema document used to derive column display hints.
// The schema is parsed via tui.ParseSchema. Any ColumnHints set directly take
// precedence over schema-derived hints on a per-key basis.
func WithSchemaJSON(schema []byte) Option {
	return func(o *ViewerOptions) { o.SchemaJSON = schema }
}

// WithDisplaySchemaJSON sets a JSON Schema document with x-kvx-* vendor extensions
// that control the interactive TUI's card-list and detail view rendering.
// The schema is parsed via tui.ParseSchemaWithDisplay. Column hints derived from
// the schema are merged with any programmatic ColumnHints (programmatic take precedence).
func WithDisplaySchemaJSON(schema []byte) Option {
	return func(o *ViewerOptions) { o.DisplaySchemaJSON = schema }
}

// WithDisplaySchema sets a pre-parsed or programmatically constructed kvx DisplaySchema.
func WithDisplaySchema(schema *tui.DisplaySchema) Option {
	return func(o *ViewerOptions) { o.DisplaySchema = schema }
}

// WithSplitPreview sets the interactive split-preview mode ("auto", "always", "off").
func WithSplitPreview(mode string) Option {
	return func(o *ViewerOptions) { o.SplitPreview = mode }
}

// WithSplitRatio sets the left-pane width fraction for split preview (0.2..0.8).
func WithSplitRatio(ratio float64) Option {
	return func(o *ViewerOptions) { o.SplitRatio = ratio }
}

// WithOnFormSubmit sets the submit callback for interactive x-kvx-form sessions.
func WithOnFormSubmit(fn tui.FormSubmitFunc) Option {
	return func(o *ViewerOptions) { o.OnFormSubmit = fn }
}

// WithOnFormPreview sets the preview callback for interactive x-kvx-form sessions.
func WithOnFormPreview(fn tui.FormPreviewFunc) Option {
	return func(o *ViewerOptions) { o.OnFormPreview = fn }
}

// WithShellDialect sets the shell quoting dialect for x-kvx-form command output.
func WithShellDialect(dialect tui.ShellDialect) Option {
	return func(o *ViewerOptions) { o.ShellDialect = dialect }
}

// WithUpdates sets a channel that streams live root snapshots to an interactive TUI.
func WithUpdates(ch <-chan any) Option {
	return func(o *ViewerOptions) { o.Updates = ch }
}

// WithStartKeys supplies scripted keystrokes for interactive tests and snapshots.
func WithStartKeys(keys []string) Option {
	return func(o *ViewerOptions) { o.StartKeys = keys }
}

// WithProgramOptions appends Bubble Tea program options for interactive runs (e.g. headless tests).
func WithProgramOptions(opts ...tea.ProgramOption) Option {
	return func(o *ViewerOptions) {
		o.ProgramOptions = append(o.ProgramOptions, opts...)
	}
}

// WithColumnarMode controls when arrays of objects render as multi-column tables.
// Valid values: tui.ColumnarModeAuto ("auto"), tui.ColumnarModeAlways ("always"),
// tui.ColumnarModeNever ("never"). Use "always" when data is intentionally multi-column
// regardless of key homogeneity.
func WithColumnarMode(mode string) Option {
	return func(o *ViewerOptions) { o.ColumnarMode = mode }
}

// WithArrayStyle sets the array index display style for list rendering.
// Valid values: "index" (default), "numbered", "bullet", "none".
func WithArrayStyle(style string) Option {
	return func(o *ViewerOptions) { o.ArrayStyle = style }
}

// WithGroupBy partitions table and list rows into labeled sections by field.
func WithGroupBy(field string) Option {
	return func(o *ViewerOptions) { o.GroupBy = field }
}

// WithSummaryFooter sets an optional one-line summary rendered below human output.
func WithSummaryFooter(summary string) Option {
	return func(o *ViewerOptions) { o.SummaryFooter = summary }
}

// WithAutoDecode sets the auto-decode mode for serialized scalars (JWT, JSON, YAML, TOML)
// in interactive mode. Valid values: "" (manual only), AutoDecodeLazy ("lazy"),
// AutoDecodeEager ("eager").
func WithAutoDecode(mode string) Option {
	return func(o *ViewerOptions) { o.AutoDecode = mode }
}

// WithOmitEmpty suppresses empty values when rendering trees and vertical lists.
func WithOmitEmpty(omitEmpty bool) Option {
	return func(o *ViewerOptions) { o.OmitEmpty = omitEmpty }
}

// WithContext sets the context for CEL expression evaluation.
// This enables context-dependent features like debug.out when Writer is in context.
func WithContext(ctx context.Context) Option {
	return func(o *ViewerOptions) { o.Ctx = ctx }
}

// View displays data using kvx (table or interactive based on options).
// If Expression is set, it filters/transforms the data before display.
// If Interactive is true, launches the TUI; otherwise renders a static table.
func View(data any, opts ...Option) error {
	_, err := ViewWithResult(data, opts...)
	return err
}

// ViewWithResult displays data using kvx and returns interactive session exit
// metadata (such as whether the output action wrote to stdout).
func ViewWithResult(data any, opts ...Option) (RunResult, error) {
	options := DefaultViewerOptions()
	for _, opt := range opts {
		opt(options)
	}

	// Load data using kvx's LoadObject (normalizing non-string-key maps first so
	// CEL maps like {80: "http"} render cleanly in both TTY and piped modes).
	prepared, err := normalizeNonStringMaps(data)
	if err != nil {
		return RunResult{}, fmt.Errorf("failed to load data: %w", err)
	}
	root, err := core.LoadObject(prepared)
	if err != nil {
		return RunResult{}, fmt.Errorf("failed to load data: %w", err)
	}

	// Apply per-item Where filter before Expression (consistent with writeStructured).
	root, err = applyWhereFilter(options.Where, root)
	if err != nil {
		return RunResult{}, err
	}

	// Apply CEL expression filter if provided
	if options.Expression != "" {
		ctx := options.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		root, err = EvaluateWithScafctlCEL(ctx, options.Expression, root)
		if err != nil {
			return RunResult{}, fmt.Errorf("expression evaluation failed: %w", err)
		}
	}

	// Interactive mode: launch TUI before scalar plain-text shortcuts so -i
	// works consistently regardless of data shape.
	if options.Interactive {
		if len(options.ProgramOptions) == 0 && !IsTerminal(options.Out) {
			return RunResult{}, fmt.Errorf("%w; use -o json or -o yaml for piped output", ErrNonInteractive)
		}
		return runInteractiveWithResult(root, options, nil)
	}

	// Scalar values (and simple arrays of scalars, including typed Go slices)
	// render as plain text lines without borders or headers in default/table/list
	// layouts, while card, tree, graph, and mermaid layouts render structured views.
	if options.Layout != "tree" && options.Layout != "mermaid" && options.Layout != "card" && options.Layout != "graph" {
		if val, ok := scalarValue(root); ok {
			fmt.Fprintln(options.Out, val)
			return RunResult{}, nil
		}
		if elems, ok := scalarSliceElements(root); ok {
			for _, elem := range elems {
				fmt.Fprintln(options.Out, elem)
			}
			return RunResult{}, nil
		}
	}

	// Non-interactive: render based on layout
	switch options.Layout {
	case "list":
		renderList(root, options)
	case "card":
		renderCard(root, options)
	case "tree":
		renderTree(root, options)
	case "graph":
		renderGraph(root, options)
	case "mermaid":
		renderMermaid(root, options)
	case "table":
		renderTable(root, options)
	default:
		// "auto" and empty delegate to kvx's FormatAuto renderer (cards for
		// x-kvx-detail objects, trees for nested maps, plain text for scalars,
		// and priority-elided tables with Title Case headers for collections).
		renderAuto(root, options)
	}
	return RunResult{}, nil
}

// renderAuto outputs data using kvx's automatic layout selection.
func renderAuto(root any, options *ViewerOptions) {
	var hints map[string]tui.ColumnHint
	var ds *tui.DisplaySchema
	groupBy := ""
	summaryFooter := ""
	if options.Expression == "" {
		ds = effectiveDisplaySchema(options)
		hints = resolveEffectiveColumnHints(options.SchemaJSON, options.DisplaySchemaJSON, options.ColumnHints)
		groupBy = options.GroupBy
		summaryFooter = options.SummaryFooter
	} else {
		hints = resolveColumnHints(options.SchemaJSON, options.ColumnHints)
	}
	if shouldNormalizeSliceKeys(options.ColumnarMode, options.ColumnOrder, hints, ds) {
		root = normalizeSliceKeys(root)
	}
	// Guard array schemas that define both x-kvx-list and x-kvx-detail so they
	// do not hijack single-object map rendering into a detail card.
	schemaForAuto := ds
	if ds != nil && ds.List != nil && isMapNode(root) {
		schemaForAuto = nil
	}
	output := renderAutoLocked(root, tui.TableOptions{
		AppName:       options.AppName,
		Path:          "_",
		Bordered:      true,
		Width:         options.Width,
		NoColor:       options.NoColor,
		ColumnOrder:   options.ColumnOrder,
		ColumnHints:   hints,
		ColumnarMode:  options.ColumnarMode,
		ArrayStyle:    options.ArrayStyle,
		HiddenColumns: hiddenColumnsFromHints(hints),
		Schema:        schemaForAuto,
		GroupByField:  groupBy,
		SummaryFooter: summaryFooter,
		OmitEmpty:     options.OmitEmpty,
	})
	fmt.Fprint(options.Out, output)
}

// renderTable outputs data as a bordered table, detail card, or execution plan (non-interactive).
func renderTable(root any, options *ViewerOptions) {
	var hints map[string]tui.ColumnHint
	var ds *tui.DisplaySchema
	groupBy := ""
	summaryFooter := ""
	if options.Expression == "" {
		ds = effectiveDisplaySchema(options)
		hints = resolveEffectiveColumnHints(options.SchemaJSON, options.DisplaySchemaJSON, options.ColumnHints)
		groupBy = options.GroupBy
		summaryFooter = options.SummaryFooter
	} else {
		hints = resolveColumnHints(options.SchemaJSON, options.ColumnHints)
	}
	if shouldNormalizeSliceKeys(options.ColumnarMode, options.ColumnOrder, hints, ds) {
		root = normalizeSliceKeys(root)
	}
	tableOpts := tui.TableOptions{
		AppName:       options.AppName,
		Path:          "_",
		Bordered:      true,
		Width:         options.Width,
		NoColor:       options.NoColor,
		ColumnOrder:   options.ColumnOrder,
		ColumnHints:   hints,
		ColumnarMode:  options.ColumnarMode,
		ArrayStyle:    options.ArrayStyle,
		HiddenColumns: hiddenColumnsFromHints(hints),
		Schema:        ds,
		GroupByField:  groupBy,
		SummaryFooter: summaryFooter,
		OmitEmpty:     options.OmitEmpty,
	}

	var output string
	isAuto := options.Layout == "" || options.Layout == "auto"
	switch {
	case isAuto && ds != nil && ds.Plan != nil:
		output = renderAutoLocked(root, tableOpts)
	case isAuto && ds != nil && ds.Detail != nil && ds.List == nil && isMapNode(root):
		output = renderCardLocked(root, tableOpts)
	default:
		output = renderTableLocked(root, tableOpts)
	}
	fmt.Fprint(options.Out, output)
}

func isMapNode(v any) bool {
	_, ok := v.(map[string]any)
	return ok
}

// renderCard outputs data as an unclipped, width-wrapped x-kvx-detail card.
func renderCard(root any, options *ViewerOptions) {
	var hints map[string]tui.ColumnHint
	var ds *tui.DisplaySchema
	groupBy := ""
	summaryFooter := ""
	if options.Expression == "" {
		hints, ds = resolveDisplaySchemaAndHints(options)
		groupBy = options.GroupBy
		summaryFooter = options.SummaryFooter
	} else {
		hints = resolveColumnHints(options.SchemaJSON, options.ColumnHints)
	}
	cardHints := tuiColumnHintsForDisplaySchema(hints, ds)
	output := renderCardLocked(root, tui.TableOptions{
		AppName:       options.AppName,
		Path:          "_",
		Bordered:      true,
		Width:         options.Width,
		NoColor:       options.NoColor,
		ColumnOrder:   options.ColumnOrder,
		ColumnHints:   cardHints,
		HiddenColumns: hiddenColumnsFromHints(cardHints),
		Schema:        ds,
		GroupByField:  groupBy,
		SummaryFooter: summaryFooter,
		OmitEmpty:     options.OmitEmpty,
	})
	fmt.Fprint(options.Out, output)
}

// renderGraph outputs data as a phased terminal DAG using x-kvx-graph.
func renderGraph(root any, options *ViewerOptions) {
	var hints map[string]tui.ColumnHint
	var ds *tui.DisplaySchema
	if options.Expression == "" {
		hints, ds = resolveDisplaySchemaAndHints(options)
	} else {
		hints = resolveColumnHints(options.SchemaJSON, options.ColumnHints)
	}
	var graphCfg *tui.GraphDisplayConfig
	if ds != nil {
		graphCfg = ds.Graph
	}
	noColor := options.NoColor || (options.Out != nil && !IsTerminal(options.Out))
	output := renderGraphLocked(root, tui.GraphOptions{
		Width:       options.Width,
		NoColor:     noColor,
		Config:      graphCfg,
		ColumnHints: hints,
	})
	fmt.Fprint(options.Out, output)
}

func effectiveDisplaySchema(options *ViewerOptions) *tui.DisplaySchema {
	if options.DisplaySchema != nil {
		return options.DisplaySchema
	}
	return resolveDisplaySchema(options.DisplaySchemaJSON)
}

func resolveDisplaySchemaAndHints(options *ViewerOptions) (map[string]tui.ColumnHint, *tui.DisplaySchema) {
	hints := resolveColumnHints(options.SchemaJSON, options.ColumnHints)
	if options.DisplaySchema != nil {
		return hints, options.DisplaySchema
	}
	if len(options.DisplaySchemaJSON) == 0 {
		return hints, nil
	}
	schemaHints, ds, err := tui.ParseSchemaWithDisplay(options.DisplaySchemaJSON)
	if err != nil {
		return hints, nil
	}
	if len(schemaHints) == 0 {
		return hints, ds
	}
	merged := make(map[string]tui.ColumnHint, len(schemaHints)+len(hints))
	for k, v := range schemaHints {
		merged[k] = v
	}
	for k, v := range hints {
		if prev, exists := merged[k]; exists {
			v = inheritSemanticHint(v, prev)
		}
		merged[k] = v
	}
	return merged, ds
}

func renderAutoLocked(root any, opts tui.TableOptions) string {
	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()
	return tui.Render(root, tui.FormatAuto, opts)
}

func renderCardLocked(root any, opts tui.TableOptions) string {
	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()
	return tui.RenderCard(root, opts)
}

func renderTableLocked(root any, opts tui.TableOptions) string {
	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()
	return tui.RenderTable(root, opts)
}

func renderListLocked(root any, opts tui.ListOptions) string {
	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()
	return tui.RenderList(root, opts)
}

func renderGraphLocked(root any, opts tui.GraphOptions) string {
	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()
	return tui.RenderGraph(root, opts)
}

func renderTreeLocked(root any, opts tui.TreeOptions) string {
	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()
	return tui.RenderTree(root, opts)
}

func renderMermaidLocked(root any, opts tui.MermaidOptions) string {
	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()
	return tui.RenderMermaid(root, opts)
}

// resolveColumnHints merges schema-derived hints with programmatic hints.
// Programmatic hints take precedence over schema-derived ones on a per-key basis,
// while inheriting semantic format metadata when omitted programmatically.
func resolveColumnHints(schemaJSON []byte, programmatic map[string]tui.ColumnHint) map[string]tui.ColumnHint {
	if len(schemaJSON) == 0 && len(programmatic) == 0 {
		return nil
	}

	var merged map[string]tui.ColumnHint

	if len(schemaJSON) > 0 {
		parsed, err := tui.ParseSchema(schemaJSON)
		if err == nil {
			merged = parsed
		}
	}

	if len(programmatic) > 0 {
		if merged == nil {
			cloned := make(map[string]tui.ColumnHint, len(programmatic))
			for k, v := range programmatic {
				cloned[k] = v
			}
			return cloned
		}
		for k, v := range programmatic {
			if prev, exists := merged[k]; exists {
				v = inheritSemanticHint(v, prev)
			}
			merged[k] = v
		}
	}

	return merged
}

// resolveEffectiveColumnHints merges hints from DisplaySchemaJSON, SchemaJSON,
// and programmatic ColumnHints in increasing precedence order while preserving
// semantic format metadata (x-kvx-format, bounds, alignment) from lower layers
// whenever an overriding hint does not declare its own Format.
func resolveEffectiveColumnHints(schemaJSON, displaySchemaJSON []byte, programmatic map[string]tui.ColumnHint) map[string]tui.ColumnHint {
	if len(schemaJSON) == 0 && len(displaySchemaJSON) == 0 && len(programmatic) == 0 {
		return nil
	}

	merged := make(map[string]tui.ColumnHint)
	if len(displaySchemaJSON) > 0 {
		if parsed, err := tui.ParseSchema(displaySchemaJSON); err == nil {
			for k, v := range parsed {
				merged[k] = v
			}
		}
	}
	if len(schemaJSON) > 0 {
		if parsed, err := tui.ParseSchema(schemaJSON); err == nil {
			for k, v := range parsed {
				if prev, exists := merged[k]; exists {
					v = inheritSemanticHint(v, prev)
				}
				merged[k] = v
			}
		}
	}
	for k, v := range programmatic {
		if prev, exists := merged[k]; exists {
			v = inheritSemanticHint(v, prev)
		}
		merged[k] = v
	}
	if len(merged) == 0 {
		return nil
	}
	return merged
}

func inheritSemanticHint(dst, src tui.ColumnHint) tui.ColumnHint {
	if dst.Format == "" && src.Format != "" {
		dst.Format = src.Format
		if dst.Min == nil {
			dst.Min = src.Min
		}
		if dst.Max == nil {
			dst.Max = src.Max
		}
		if dst.Align == "" {
			dst.Align = src.Align
		}
	}
	return dst
}

// renderList outputs data as a key-value list (non-interactive).
func renderList(root any, options *ViewerOptions) {
	var hints map[string]tui.ColumnHint
	var ds *tui.DisplaySchema
	groupBy := ""
	summaryFooter := ""
	if options.Expression == "" {
		ds = effectiveDisplaySchema(options)
		hints = resolveEffectiveColumnHints(options.SchemaJSON, options.DisplaySchemaJSON, options.ColumnHints)
		groupBy = options.GroupBy
		if groupBy == "" && ds != nil {
			groupBy = ds.EffectiveGroupBy()
		}
		summaryFooter = options.SummaryFooter
		if summaryFooter == "" && ds != nil {
			summaryFooter = ds.SummaryFooter
		}
	} else {
		hints = resolveColumnHints(options.SchemaJSON, options.ColumnHints)
	}
	output := renderListLocked(root, tui.ListOptions{
		NoColor:       options.NoColor,
		ArrayStyle:    options.ArrayStyle,
		HiddenColumns: hiddenColumnsFromHints(hints),
		ColumnOrder:   options.ColumnOrder,
		ColumnHints:   hints,
		GroupByField:  groupBy,
		SummaryFooter: summaryFooter,
		Width:         options.Width,
		OmitEmpty:     options.OmitEmpty,
	})
	fmt.Fprint(options.Out, output)
}

// hiddenColumnsFromHints extracts column names marked as Hidden from a ColumnHint map.
func hiddenColumnsFromHints(hints map[string]tui.ColumnHint) []string {
	if len(hints) == 0 {
		return nil
	}
	var hidden []string
	for k, v := range hints {
		if v.Hidden {
			hidden = append(hidden, k)
		}
	}
	slices.Sort(hidden)
	return hidden
}

// resolveDisplaySchema parses a DisplaySchemaJSON document and returns the
// display schema, or nil if the input is empty or invalid. Used to pass
// schema-derived column ordering to non-interactive renderers.
func resolveDisplaySchema(displaySchemaJSON []byte) *tui.DisplaySchema {
	if len(displaySchemaJSON) == 0 {
		return nil
	}
	_, ds, err := tui.ParseSchemaWithDisplay(displaySchemaJSON)
	if err != nil {
		return nil
	}
	return ds
}

// renderTree outputs data as an ASCII tree structure.
func renderTree(root any, options *ViewerOptions) {
	expandArrays := false
	if elems, ok := scalarSliceElements(root); ok {
		root = elems
		expandArrays = true
	}
	output := renderTreeLocked(root, tui.TreeOptions{
		ArrayStyle:   options.ArrayStyle,
		ExpandArrays: expandArrays,
		OmitEmpty:    options.OmitEmpty,
		ColumnOrder:  options.ColumnOrder,
	})
	fmt.Fprint(options.Out, output)
}

// renderMermaid outputs data as a Mermaid flowchart diagram.
func renderMermaid(root any, options *ViewerOptions) {
	expandArrays := false
	if elems, ok := scalarSliceElements(root); ok {
		root = elems
		expandArrays = true
	}
	output := renderMermaidLocked(root, tui.MermaidOptions{
		ArrayStyle:   options.ArrayStyle,
		ExpandArrays: expandArrays,
	})
	fmt.Fprint(options.Out, output)
}

func runInteractiveWithResult(root any, options *ViewerOptions, extraTeaOpts []tea.ProgramOption) (RunResult, error) {
	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()

	cfg, err := buildTUIConfigLocked(options)
	if err != nil {
		return RunResult{}, err
	}

	teaOpts := make([]tea.ProgramOption, 0, len(options.ProgramOptions)+len(extraTeaOpts)+2)
	if options.In != nil && options.Out != nil {
		teaOpts = append(teaOpts, tui.WithIO(options.In, options.Out)...)
	}
	teaOpts = append(teaOpts, options.ProgramOptions...)
	teaOpts = append(teaOpts, extraTeaOpts...)

	ctx := options.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	return tui.RunWithResultContext(ctx, root, cfg, teaOpts...)
}

// RunInteractiveWithProgramOptions launches the kvx interactive TUI with
// explicit Bubble Tea program options (such as tea.WithWindowSize) while
// holding tuiLifecycleMu to serialize upstream kvx global lifecycle state.
func RunInteractiveWithProgramOptions(data any, teaOpts []tea.ProgramOption, opts ...Option) error {
	_, err := RunInteractiveWithResult(data, teaOpts, opts...)
	return err
}

// RunInteractiveWithResult launches the kvx interactive TUI with explicit
// Bubble Tea program options and returns session exit metadata.
func RunInteractiveWithResult(data any, teaOpts []tea.ProgramOption, opts ...Option) (RunResult, error) {
	options := DefaultViewerOptions()
	for _, opt := range opts {
		opt(options)
	}

	root, err := core.LoadObject(data)
	if err != nil {
		return RunResult{}, fmt.Errorf("failed to load data: %w", err)
	}

	return runInteractiveWithResult(root, options, teaOpts)
}

// IsTerminal checks if the writer is a terminal (TTY).
// Returns true if the writer supports interactive output.
func IsTerminal(out io.Writer) bool {
	if f, ok := out.(*os.File); ok {
		return term.IsTerminal(int(f.Fd())) //nolint:gosec // G115: file descriptor fits in int on all supported platforms
	}
	return false
}

// ShouldDisableColor reports whether ANSI color output should be suppressed
// for w: true when --no-color is enabled or stdout is not an interactive TTY
// (e.g. piped output or non-TTY buffers).
func ShouldDisableColor(w *writer.Writer) bool {
	if w == nil || w.NoColor() {
		return true
	}
	ios := w.IOStreams()
	return ios == nil || !IsTerminal(ios.Out)
}

// RenderTable renders data as a non-interactive table string.
// This is useful when you need the table output as a string rather than writing to a stream.
func RenderTable(data any, opts tui.TableOptions) (string, error) {
	root, err := core.LoadObject(data)
	if err != nil {
		return "", fmt.Errorf("failed to load data: %w", err)
	}

	if shouldNormalizeSliceKeys(opts.ColumnarMode, opts.ColumnOrder, opts.ColumnHints, opts.Schema) {
		root = normalizeSliceKeys(root)
	}

	return renderTableLocked(root, opts), nil
}

// RenderList renders data as a non-interactive list string.
// This is useful when you need the list output as a string rather than writing to a stream.
func RenderList(data any, opts tui.ListOptions) (string, error) {
	root, err := core.LoadObject(data)
	if err != nil {
		return "", fmt.Errorf("failed to load data: %w", err)
	}

	return renderListLocked(root, opts), nil
}

// RenderCard renders a single object or slice of objects as an unclipped,
// width-wrapped x-kvx-detail card string.
func RenderCard(data any, opts tui.TableOptions) (string, error) {
	root, err := core.LoadObject(data)
	if err != nil {
		return "", fmt.Errorf("failed to load data: %w", err)
	}

	return renderCardLocked(root, opts), nil
}

// RenderGraph renders workflow or dependency data as a phased terminal DAG string.
func RenderGraph(data any, opts tui.GraphOptions) (string, error) {
	root, err := core.LoadObject(data)
	if err != nil {
		return "", fmt.Errorf("failed to load data: %w", err)
	}

	return renderGraphLocked(root, opts), nil
}

// Snapshot renders a non-interactive snapshot of the TUI and returns it as a string.
// This produces the same visual output as interactive mode but without blocking for input,
// making it suitable for tests and non-TTY environments.
func Snapshot(data any, opts ...Option) (string, error) {
	options := DefaultViewerOptions()
	for _, opt := range opts {
		opt(options)
	}

	root, err := core.LoadObject(data)
	if err != nil {
		return "", fmt.Errorf("failed to load data: %w", err)
	}

	// Apply per-item Where filter before Expression (consistent with writeStructured).
	root, err = applyWhereFilter(options.Where, root)
	if err != nil {
		return "", err
	}

	// Apply CEL expression filter if provided
	if options.Expression != "" {
		ctx := options.Ctx
		if ctx == nil {
			ctx = context.Background()
		}
		root, err = EvaluateWithScafctlCEL(ctx, options.Expression, root)
		if err != nil {
			return "", fmt.Errorf("expression evaluation failed: %w", err)
		}
	}

	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()

	cfg, cfgErr := buildTUIConfigLocked(options)
	if cfgErr != nil {
		return "", fmt.Errorf("failed to build TUI config: %w", cfgErr)
	}
	cfg.HideFooter = true
	return tui.RenderSnapshot(root, cfg), nil
}

// buildTUIConfig creates a tui.Config from ViewerOptions while serializing
// upstream kvx DefaultConfig access.
func buildTUIConfig(options *ViewerOptions) (tui.Config, error) {
	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()
	return buildTUIConfigLocked(options)
}

// buildTUIConfigLocked creates a tui.Config from ViewerOptions; caller must hold tuiLifecycleMu.
func buildTUIConfigLocked(options *ViewerOptions) (tui.Config, error) {
	cfg := tui.DefaultConfig()
	cfg.AppName = options.AppName
	cfg.NoColor = options.NoColor
	cfg.Width = options.Width
	cfg.Height = options.Height

	ctx := options.Ctx
	if ctx == nil {
		ctx = context.Background()
	}
	w := options.Writer
	if w == nil && options.Ctx != nil {
		w = writer.FromContext(options.Ctx)
	}
	provider, err := NewScafctlCELProvider(ctx, w)
	if err != nil {
		return tui.Config{}, fmt.Errorf("failed to setup CEL provider: %w", err)
	}
	cfg.ExpressionProvider = provider

	if options.Theme != "" {
		cfg.ThemeName = options.Theme
	}
	if options.HelpTitle != "" {
		cfg.HelpAboutTitle = options.HelpTitle
	}
	if len(options.HelpLines) > 0 {
		cfg.HelpAboutLines = options.HelpLines
	}
	if options.InitialExpr != "" {
		cfg.InitialExpr = options.InitialExpr
	}
	if options.SplitPreview != "" {
		cfg.SplitPreview = options.SplitPreview
	}
	if options.SplitRatio > 0 {
		cfg.SplitRatio = options.SplitRatio
	}
	if options.OnFormSubmit != nil {
		cfg.OnFormSubmit = options.OnFormSubmit
	}
	if options.OnFormPreview != nil {
		cfg.OnFormPreview = options.OnFormPreview
	}
	if options.ShellDialect != "" {
		cfg.ShellDialect = options.ShellDialect
	}
	if options.Updates != nil {
		cfg.Updates = options.Updates
	}
	if len(options.StartKeys) > 0 {
		cfg.StartKeys = options.StartKeys
	}
	if options.AutoDecode != "" {
		cfg.AutoDecode = options.AutoDecode
	}

	// Skip root presentation settings (summary footer, display schema, grouping)
	// when a CEL expression transforms the data, so projected results do not
	// retain stale root counts, card sections, or hidden fields.
	var displayHints map[string]tui.ColumnHint
	if options.Expression == "" {
		if options.SummaryFooter != "" {
			cfg.SummaryFooter = options.SummaryFooter
		}

		// Apply display schema (x-kvx-* extensions) for rich card-list, detail, graph, diff, and form views.
		// Also merge schema-derived and programmatic column hints onto cfg.ColumnHints.
		if options.DisplaySchema != nil {
			cfg.DisplaySchema = options.DisplaySchema
		} else if len(options.DisplaySchemaJSON) > 0 {
			schemaHints, displaySchema, err := tui.ParseSchemaWithDisplay(options.DisplaySchemaJSON)
			if err != nil {
				return tui.Config{}, fmt.Errorf("failed to parse display schema: %w", err)
			}
			if displaySchema != nil {
				cfg.DisplaySchema = displaySchema
			}
			displayHints = schemaHints
		}

		if options.GroupBy != "" {
			if cfg.DisplaySchema != nil {
				dsCopy := *cfg.DisplaySchema
				dsCopy.GroupBy = options.GroupBy
				cfg.DisplaySchema = &dsCopy
			} else {
				cfg.DisplaySchema = &tui.DisplaySchema{GroupBy: options.GroupBy}
			}
		}
	}

	merged := make(map[string]tui.ColumnHint)
	for k, v := range displayHints {
		merged[k] = v
	}
	if len(options.SchemaJSON) > 0 {
		if parsed, err := tui.ParseSchema(options.SchemaJSON); err == nil {
			for k, v := range parsed {
				if prev, exists := merged[k]; exists {
					v = inheritSemanticHint(v, prev)
				}
				merged[k] = v
			}
		}
	}
	for k, v := range options.ColumnHints {
		if prev, exists := merged[k]; exists {
			v = inheritSemanticHint(v, prev)
		}
		merged[k] = v
	}
	if len(merged) > 0 {
		options.ColumnHints = merged
		cfg.ColumnHints = tuiColumnHintsForDisplaySchema(merged, cfg.DisplaySchema)
	}
	if cfg.DisplaySchema != nil && len(cfg.DisplaySchema.ColumnHints) > 0 {
		cfg.DisplaySchema = unhideDetailSectionFields(cfg.DisplaySchema)
	}

	return cfg, nil
}

// tuiColumnHintsForDisplaySchema copies merged column hints for the interactive
// TUI while clearing table-only Hidden flags on fields explicitly referenced by
// x-kvx-detail sections (unless also listed in x-kvx-detail.hiddenFields). This
// keeps CLI tables compact without hiding detail-card sections during -i drill-down.
func tuiColumnHintsForDisplaySchema(merged map[string]tui.ColumnHint, ds *tui.DisplaySchema) map[string]tui.ColumnHint {
	if len(merged) == 0 {
		return nil
	}
	out := maps.Clone(merged)
	for field := range detailVisibleFields(ds) {
		if h, ok := out[field]; ok && h.Hidden {
			h.Hidden = false
			out[field] = h
		}
	}
	return out
}

func unhideDetailSectionFields(ds *tui.DisplaySchema) *tui.DisplaySchema {
	visible := detailVisibleFields(ds)
	if len(visible) == 0 {
		return ds
	}
	var dsCopy *tui.DisplaySchema
	for field := range visible {
		if h, ok := ds.ColumnHints[field]; ok && h.Hidden {
			if dsCopy == nil {
				cp := *ds
				cp.ColumnHints = maps.Clone(ds.ColumnHints)
				dsCopy = &cp
			}
			h.Hidden = false
			dsCopy.ColumnHints[field] = h
		}
	}
	if dsCopy == nil {
		return ds
	}
	return dsCopy
}

func detailVisibleFields(ds *tui.DisplaySchema) map[string]bool {
	if ds == nil || ds.Detail == nil {
		return nil
	}
	explicitHidden := make(map[string]bool, len(ds.Detail.HiddenFields))
	for _, f := range ds.Detail.HiddenFields {
		explicitHidden[f] = true
	}
	visible := make(map[string]bool)
	if ds.Detail.TitleField != "" && !explicitHidden[ds.Detail.TitleField] {
		visible[ds.Detail.TitleField] = true
	}
	for _, sec := range ds.Detail.Sections {
		for _, f := range sec.Fields {
			if f != "" && !explicitHidden[f] {
				visible[f] = true
			}
		}
	}
	return visible
}
