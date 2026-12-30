// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package kvx

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"golang.org/x/term"
)

var (
	// ErrCancelled is returned when an interactive prompt or form is aborted
	// via Esc, Ctrl+C, or context cancellation.
	ErrCancelled = tui.ErrCancelled

	// ErrNonInteractive is returned when interactive TUI rendering, forms, or
	// prompting cannot run because terminal I/O is unavailable or blocked by the
	// safety gate (non-TTY, CI, --no-input, --quiet, structured output, piped
	// stdin, or API/MCP execution context).
	ErrNonInteractive = tui.ErrNonInteractive

	// ErrEmptyOptions is returned when SelectOne is called with no options.
	ErrEmptyOptions = tui.ErrEmptyOptions
)

type promptHooksContextKey struct{}

type promptOutputFormatContextKey struct{}

// WithPromptOutputFormat attaches a parsed OutputFormat to ctx so CheckPromptGate
// enforces structured/non-interactive output suppression even when a nested
// component (such as loginui) does not directly inspect Cobra flags.
func WithPromptOutputFormat(ctx context.Context, format OutputFormat) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, promptOutputFormatContextKey{}, format)
}

// PromptOutputFormatFromContext returns the OutputFormat attached to ctx, or "".
func PromptOutputFormatFromContext(ctx context.Context) OutputFormat {
	if ctx == nil {
		return ""
	}
	format, _ := ctx.Value(promptOutputFormatContextKey{}).(OutputFormat)
	return format
}

// PromptHooks allows callers and tests to inject deterministic interactive
// form and prompt handlers through context without requiring an OS PTY or
// mutating package-level state.
type PromptHooks struct {
	// BypassTTY skips the OS terminal and CI environment checks inside
	// CheckPromptGate while still enforcing --no-input, --quiet, API context,
	// StdinConsumed, and structured output format guards.
	BypassTTY bool

	RunForm      func(ctx context.Context, opts FormRunOptions) (*tui.FormResult, error)
	Confirm      func(ctx context.Context, label string, opts ...tui.PromptOption) (bool, error)
	PromptSecret func(ctx context.Context, label string, opts ...tui.PromptOption) (string, error)
	PromptText   func(ctx context.Context, label string, opts ...tui.PromptOption) (string, error)
	SelectOne    func(ctx context.Context, label string, options []tui.SelectOption, opts ...tui.PromptOption) (string, error)
}

// WithPromptHooks attaches hooks to ctx so interactive prompt/form calls
// dispatch to hooks instead of opening a live terminal session.
func WithPromptHooks(ctx context.Context, hooks *PromptHooks) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, promptHooksContextKey{}, hooks)
}

// PromptHooksFromContext returns any PromptHooks attached to ctx, or nil.
func PromptHooksFromContext(ctx context.Context) *PromptHooks {
	if ctx == nil {
		return nil
	}
	hooks, _ := ctx.Value(promptHooksContextKey{}).(*PromptHooks)
	return hooks
}

// PromptGateOptions captures the execution environment signals checked before
// any interactive prompt or form is allowed to run.
type PromptGateOptions struct {
	IOStreams     *terminal.IOStreams
	CliParams     *settings.Run
	OutputFormat  OutputFormat
	StdinConsumed bool
	NoInput       bool
}

// FormRunOptions configures a schema-driven interactive form execution.
type FormRunOptions struct {
	Gate          PromptGateOptions
	AppName       string
	InitialValues map[string]any
	SchemaJSON    []byte
	NoColor       bool
	Width         int
	Height        int
	OnFormPreview tui.FormPreviewFunc
	OnFormSubmit  tui.FormSubmitFunc
	StartKeys     []string
	ShellDialect  tui.ShellDialect
}

// IsInputTerminal reports whether in is backed by an interactive terminal (TTY).
func IsInputTerminal(in io.Reader) bool {
	if f, ok := in.(*os.File); ok {
		fd := f.Fd()
		if fd <= uintptr(math.MaxInt) {
			return term.IsTerminal(int(fd))
		}
	}
	return false
}

// IsCIEnv reports whether standard CI environment variables indicate a
// non-interactive automation environment.
func IsCIEnv() bool {
	if ci := strings.TrimSpace(os.Getenv("CI")); ci != "" && ci != "0" && !strings.EqualFold(ci, "false") {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("GITHUB_ACTIONS")), "true") {
		return true
	}
	return false
}

// CheckPromptGate enforces the strict non-interactive safety invariant.
// It returns nil only when interactive terminal prompting is safe, and wraps
// ErrNonInteractive (or ctx.Err()) otherwise.
func CheckPromptGate(ctx context.Context, opts PromptGateOptions) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}

	if opts.NoInput || (opts.CliParams != nil && opts.CliParams.NoInput) {
		return fmt.Errorf("%w: --no-input is set", ErrNonInteractive)
	}
	if opts.CliParams != nil && opts.CliParams.EntryPointSettings.FromAPI {
		return fmt.Errorf("%w: API execution context", ErrNonInteractive)
	}
	if opts.CliParams != nil && opts.CliParams.IsQuiet {
		return fmt.Errorf("%w: --quiet is set", ErrNonInteractive)
	}
	if opts.StdinConsumed {
		return fmt.Errorf("%w: stdin is already consumed", ErrNonInteractive)
	}
	effectiveFmt := opts.OutputFormat
	if effectiveFmt == "" {
		effectiveFmt = PromptOutputFormatFromContext(ctx)
	}
	if IsStructuredFormat(effectiveFmt) ||
		IsQuietFormat(effectiveFmt) ||
		effectiveFmt == OutputFormatText ||
		effectiveFmt == OutputFormatTest ||
		effectiveFmt == OutputFormatTree {
		return fmt.Errorf("%w: output format %q is non-interactive", ErrNonInteractive, effectiveFmt)
	}

	hooks := PromptHooksFromContext(ctx)
	if hooks != nil && hooks.BypassTTY {
		return nil
	}

	if IsCIEnv() {
		return fmt.Errorf("%w: CI environment detected", ErrNonInteractive)
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("TERM")), "dumb") {
		return fmt.Errorf("%w: TERM=dumb", ErrNonInteractive)
	}
	if opts.IOStreams == nil || !IsInputTerminal(opts.IOStreams.In) || !IsTerminal(opts.IOStreams.Out) {
		return fmt.Errorf("%w: stdin and stdout must be interactive terminals", ErrNonInteractive)
	}
	return nil
}

// CanPrompt reports whether interactive prompts and forms are permitted under
// the current context and gate options.
func CanPrompt(ctx context.Context, opts PromptGateOptions) bool {
	return CheckPromptGate(ctx, opts) == nil
}

// RunPromptForm executes a schema-driven interactive form after passing the
// safety gate, delegating TUI execution to RunForm.
func RunPromptForm(ctx context.Context, opts FormRunOptions) (*FormResult, error) {
	if err := CheckPromptGate(ctx, opts.Gate); err != nil {
		return nil, err
	}
	if hooks := PromptHooksFromContext(ctx); hooks != nil && hooks.RunForm != nil {
		return hooks.RunForm(ctx, opts)
	}

	return RunForm(opts.InitialValues, opts.SchemaJSON, buildPromptFormOptions(ctx, opts)...)
}

func buildPromptFormOptions(ctx context.Context, opts FormRunOptions) []Option {
	appName := strings.TrimSpace(opts.AppName)
	if appName == "" {
		appName = settings.CliBinaryName
	}

	viewOpts := []Option{
		WithAppName(appName),
		WithNoColor(opts.NoColor || (opts.Gate.CliParams != nil && opts.Gate.CliParams.NoColor)),
	}
	if opts.ShellDialect != "" {
		viewOpts = append(viewOpts, WithShellDialect(opts.ShellDialect))
	}
	if opts.Width > 0 || opts.Height > 0 {
		viewOpts = append(viewOpts, WithDimensions(opts.Width, opts.Height))
	}
	if ctx != nil {
		viewOpts = append(viewOpts, WithContext(ctx))
	}
	if opts.OnFormPreview != nil {
		viewOpts = append(viewOpts, WithOnFormPreview(opts.OnFormPreview))
	}
	if opts.OnFormSubmit != nil {
		viewOpts = append(viewOpts, WithOnFormSubmit(opts.OnFormSubmit))
	}
	if len(opts.StartKeys) > 0 {
		viewOpts = append(viewOpts, WithStartKeys(opts.StartKeys))
	}

	var progOpts []tea.ProgramOption
	if ctx != nil {
		progOpts = append(progOpts, tea.WithContext(ctx))
	}
	if opts.Gate.IOStreams != nil {
		viewOpts = append(viewOpts, WithIO(opts.Gate.IOStreams.In, opts.Gate.IOStreams.Out))
	}
	if len(progOpts) > 0 {
		viewOpts = append(viewOpts, WithProgramOptions(progOpts...))
	}
	return viewOpts
}

func buildPromptOptions(gate PromptGateOptions, userOpts []tui.PromptOption) []tui.PromptOption {
	full := make([]tui.PromptOption, 0, len(userOpts)+2)
	if gate.IOStreams != nil {
		// Prefer stderr for inline prompts only when stderr is itself a TTY;
		// if stderr is redirected (e.g. 2>/dev/null), fall back to stdout
		// (already verified as a TTY by CheckPromptGate) so prompts remain visible.
		out := gate.IOStreams.Out
		if gate.IOStreams.ErrOut != nil && (IsTerminal(gate.IOStreams.ErrOut) || out == nil) {
			out = gate.IOStreams.ErrOut
		}
		if gate.IOStreams.In != nil || out != nil {
			full = append(full, tui.WithPromptIO(gate.IOStreams.In, out))
		}
	}
	if gate.CliParams != nil && gate.CliParams.NoColor {
		full = append(full, tui.WithPromptNoColor(true))
	}
	full = append(full, userOpts...)
	return full
}

// Confirm renders an inline [y/N] or [Y/n] confirmation prompt after passing the safety gate.
func Confirm(ctx context.Context, label string, gate PromptGateOptions, opts ...tui.PromptOption) (bool, error) {
	if err := CheckPromptGate(ctx, gate); err != nil {
		return false, err
	}
	if hooks := PromptHooksFromContext(ctx); hooks != nil && hooks.Confirm != nil {
		return hooks.Confirm(ctx, label, opts...)
	}
	return tui.Confirm(ctx, label, buildPromptOptions(gate, opts)...)
}

// PromptSecret renders an inline masked secret prompt after passing the safety gate.
func PromptSecret(ctx context.Context, label string, gate PromptGateOptions, opts ...tui.PromptOption) (string, error) {
	if err := CheckPromptGate(ctx, gate); err != nil {
		return "", err
	}
	if hooks := PromptHooksFromContext(ctx); hooks != nil && hooks.PromptSecret != nil {
		return hooks.PromptSecret(ctx, label, opts...)
	}
	return tui.PromptSecret(ctx, label, buildPromptOptions(gate, opts)...)
}

// PromptText renders an inline single-line text prompt after passing the safety gate.
func PromptText(ctx context.Context, label string, gate PromptGateOptions, opts ...tui.PromptOption) (string, error) {
	if err := CheckPromptGate(ctx, gate); err != nil {
		return "", err
	}
	if hooks := PromptHooksFromContext(ctx); hooks != nil && hooks.PromptText != nil {
		return hooks.PromptText(ctx, label, opts...)
	}
	return tui.PromptText(ctx, label, buildPromptOptions(gate, opts)...)
}

// SelectOne renders an inline single-select picker after passing the safety gate.
func SelectOne(ctx context.Context, label string, options []tui.SelectOption, gate PromptGateOptions, opts ...tui.PromptOption) (string, error) {
	if err := CheckPromptGate(ctx, gate); err != nil {
		return "", err
	}
	if hooks := PromptHooksFromContext(ctx); hooks != nil && hooks.SelectOne != nil {
		return hooks.SelectOne(ctx, label, options, opts...)
	}
	return tui.SelectOne(ctx, label, options, buildPromptOptions(gate, opts)...)
}

// RenderFormSnapshot renders a deterministic non-interactive snapshot of a
// schema-driven x-kvx-form at the dimensions specified in cfg.
func RenderFormSnapshot(initialValues map[string]any, schemaJSON []byte, cfg tui.Config) (string, error) {
	if len(schemaJSON) > 0 {
		if ds, dsErr := tui.ParseDisplaySchema(schemaJSON); dsErr == nil {
			cfg.DisplaySchema = ds
		} else {
			hints, ds, err := tui.ParseSchemaWithDisplay(schemaJSON)
			if err != nil {
				return "", fmt.Errorf("RenderFormSnapshot: %w", err)
			}
			if ds != nil {
				cfg.DisplaySchema = ds
			}
			if len(hints) > 0 && len(cfg.ColumnHints) == 0 {
				cfg.ColumnHints = hints
			}
		}
	}
	if cfg.DisplaySchema == nil || cfg.DisplaySchema.Form == nil {
		return "", fmt.Errorf("RenderFormSnapshot: schema with x-kvx-form is required")
	}

	root := map[string]any{}
	if initialValues != nil {
		root = initialValues
	}

	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()

	base := tui.DefaultConfig()
	if cfg.AppName != "" {
		base.AppName = cfg.AppName
	}
	base.Width = cfg.Width
	base.Height = cfg.Height
	base.NoColor = cfg.NoColor
	base.HideFooter = cfg.HideFooter
	base.DisplaySchema = cfg.DisplaySchema
	base.ColumnHints = cfg.ColumnHints
	base.StartKeys = cfg.StartKeys
	base.OnFormPreview = cfg.OnFormPreview
	base.OnFormSubmit = cfg.OnFormSubmit
	if cfg.ShellDialect != "" {
		base.ShellDialect = cfg.ShellDialect
	}
	if cfg.KeyMode != "" {
		base.KeyMode = cfg.KeyMode
	}

	return tui.RenderSnapshot(root, base), nil
}
