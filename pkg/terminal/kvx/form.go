// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package kvx

import (
	"fmt"

	tea "charm.land/bubbletea/v2"
	"github.com/oakwood-commons/kvx/pkg/core"
	"github.com/oakwood-commons/kvx/pkg/tui"
)

// Type aliases and constants re-exported from upstream kvx for x-kvx-form consumers.
type (
	// FormDisplayConfig controls how JSON Schema properties render as an interactive form.
	FormDisplayConfig = tui.FormDisplayConfig
	// FormFieldSchema describes a single typed field in an interactive form.
	FormFieldSchema = tui.FormFieldSchema
	// FormResult carries the outcome of an interactive form session.
	FormResult = tui.FormResult
	// FormSubmitFunc validates or handles a form submission before the TUI exits.
	FormSubmitFunc = tui.FormSubmitFunc
	// FormPreviewFunc computes a live preview payload from raw form values.
	FormPreviewFunc = tui.FormPreviewFunc
	// ShellDialect selects the target shell quoting dialect for x-kvx-form commands.
	ShellDialect = tui.ShellDialect
)

const (
	// FormArgStylePositionalKV renders arguments as positional key=value pairs.
	FormArgStylePositionalKV = tui.FormArgStylePositionalKV
	// FormArgStyleFlags renders arguments as --flag value pairs.
	FormArgStyleFlags = tui.FormArgStyleFlags
	// FormArgStyleJSON renders arguments as a JSON payload.
	FormArgStyleJSON = tui.FormArgStyleJSON
	// ShellDialectAuto auto-detects the target shell quoting dialect from the environment.
	ShellDialectAuto = tui.ShellDialectAuto
	// ShellDialectPOSIX targets POSIX shells (Bash, Zsh, sh).
	ShellDialectPOSIX = tui.ShellDialectPOSIX
	// ShellDialectPowerShell targets PowerShell.
	ShellDialectPowerShell = tui.ShellDialectPowerShell
	// MaskedSecretPlaceholder replaces secret field values in preview/copy output.
	MaskedSecretPlaceholder = tui.MaskedSecretPlaceholder
)

// DetectShellDialect inspects the current OS and shell environment variables
// to infer whether generated commands should target POSIX shells or PowerShell.
func DetectShellDialect() ShellDialect {
	return tui.DetectShellDialect()
}

// ShellQuote quotes s for safe literal interpolation in the target shell dialect.
func ShellQuote(s string, dialect ShellDialect) string {
	return tui.ShellQuote(s, dialect)
}

// RedactFormSecrets returns a shallow copy of values with secret fields masked.
func RedactFormSecrets(fc *FormDisplayConfig, values map[string]any) map[string]any {
	return tui.RedactFormSecrets(fc, values)
}

// RunForm launches a schema-driven interactive x-kvx-form TUI, exits the
// alt-screen cleanly on submit or cancel, and returns the resulting FormResult.
func RunForm(initialValues map[string]any, schemaJSON []byte, opts ...Option) (*FormResult, error) {
	options := DefaultViewerOptions()
	for _, opt := range opts {
		opt(options)
	}

	if len(options.ProgramOptions) == 0 && !IsTerminal(options.Out) {
		return nil, fmt.Errorf("%w; use -o json or -o yaml for piped output", ErrNonInteractive)
	}

	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()

	cfg, err := buildTUIConfigLocked(options)
	if err != nil {
		return nil, err
	}

	teaOpts := make([]tea.ProgramOption, 0, len(options.ProgramOptions)+2)
	if options.In != nil && options.Out != nil {
		teaOpts = append(teaOpts, tui.WithIO(options.In, options.Out)...)
	}
	teaOpts = append(teaOpts, options.ProgramOptions...)

	return tui.RunForm(initialValues, schemaJSON, cfg, teaOpts...)
}

// FormSnapshot renders a non-interactive snapshot of an x-kvx-form schema
// (using the same root-form activation rules as RunForm) for testing and previews.
func FormSnapshot(initialValues map[string]any, schemaJSON []byte, opts ...Option) (string, error) {
	options := DefaultViewerOptions()
	for _, opt := range opts {
		opt(options)
	}

	var (
		ds    *tui.DisplaySchema
		hints map[string]tui.ColumnHint
	)
	if len(schemaJSON) > 0 {
		if parsed, err := tui.ParseDisplaySchema(schemaJSON); err == nil {
			ds = parsed
		} else {
			h, d, parseErr := tui.ParseSchemaWithDisplay(schemaJSON)
			if parseErr != nil {
				return "", fmt.Errorf("failed to parse form schema: %w", parseErr)
			}
			ds = d
			hints = h
		}
	} else if options.DisplaySchema != nil {
		ds = options.DisplaySchema
	}
	if ds == nil || ds.Form == nil {
		return "", fmt.Errorf("schema with x-kvx-form is required")
	}

	dsCopy := *ds
	dsCopy.List = nil
	dsCopy.Status = nil
	dsCopy.Graph = nil
	options.DisplaySchema = &dsCopy
	options.DisplaySchemaJSON = nil
	if len(hints) > 0 && len(options.ColumnHints) == 0 {
		options.ColumnHints = hints
	}

	var root any = map[string]any{}
	if initialValues != nil {
		normalized, err := core.LoadObject(initialValues)
		if err != nil {
			return "", fmt.Errorf("failed to normalize form initial values: %w", err)
		}
		if normalized != nil {
			root = normalized
		}
	}

	tuiLifecycleMu.Lock()
	defer tuiLifecycleMu.Unlock()

	cfg, err := buildTUIConfigLocked(options)
	if err != nil {
		return "", fmt.Errorf("failed to build TUI config: %w", err)
	}
	return tui.RenderSnapshot(root, cfg), nil
}
