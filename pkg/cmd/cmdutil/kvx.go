// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package cmdutil

import (
	"context"
	"fmt"
	"io"
	"reflect"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/loader"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
)

// formatFixedTokens lists specification and filesystem tokens whose literal
// "scafctl" substring is fixed by the solution format regardless of the
// embedder's CLI binary name. Ordered longest-first so prefix tokens do not
// split longer tokens during placeholder substitution.
var formatFixedTokens = []string{
	".scafctlignore",
	".scafctl/",
	"scafctl.yaml",
	"scafctl.yml",
	"scafctl.json",
	"scafctl.io",
}

// ReplaceBinaryName replaces CLI command/brand occurrences of settings.CliBinaryName
// (and capitalized "Scafctl") in help text with binaryName while preserving
// format-fixed tokens (such as ".scafctl/vendor/" and "scafctl.io") and any
// already-substituted occurrences of binaryName (so repeated passes are
// idempotent even when binaryName itself contains "scafctl", e.g. "myscafctl").
func ReplaceBinaryName(text, binaryName string) string {
	if text == "" || binaryName == "" || binaryName == settings.CliBinaryName {
		return text
	}
	out := text
	for i, tok := range formatFixedTokens {
		placeholder := fmt.Sprintf("\x00FMT_TOKEN_%d\x00", i)
		out = strings.ReplaceAll(out, tok, placeholder)
	}
	const binPlaceholder = "\x00BIN_NAME_TOKEN\x00"
	protectExistingBin := strings.Contains(strings.ToLower(binaryName), settings.CliBinaryName)
	if protectExistingBin {
		out = strings.ReplaceAll(out, binaryName, binPlaceholder)
	}
	out = strings.NewReplacer(
		settings.CliBinaryName, binaryName,
		"Scafctl", binaryName,
	).Replace(out)
	if protectExistingBin {
		out = strings.ReplaceAll(out, binPlaceholder, binaryName)
	}
	for i, tok := range formatFixedTokens {
		placeholder := fmt.Sprintf("\x00FMT_TOKEN_%d\x00", i)
		out = strings.ReplaceAll(out, placeholder, tok)
	}
	return out
}

// StripFormatFixedTokens removes format-fixed tokens (".scafctl/", "scafctl.io",
// etc.) from text so tests can scan the remainder for unreplaced CLI binary
// name leaks.
func StripFormatFixedTokens(text string) string {
	out := text
	for _, tok := range formatFixedTokens {
		out = strings.ReplaceAll(out, tok, "")
	}
	return out
}

// ShouldUseKvx reports whether a command with a custom plain-text human view
// should route its output through kvx rather than its human plain-text formatter.
// It returns false on default -o auto (including explicit -o auto when neither
// -i, -e, nor -w is set) and true when any non-auto format (-o json|yaml|table|
// list|card|tree|mermaid|graph|text|csv|toml|quiet|test) or -i/-e/-w is requested.
func ShouldUseKvx(opts *kvx.OutputOptions) bool {
	if opts == nil {
		return false
	}
	return !kvx.IsAutoFormat(opts.Format) ||
		opts.Interactive ||
		opts.Expression != "" ||
		opts.Where != ""
}

type errTrackingWriter struct {
	w   io.Writer
	err error
}

func (ew *errTrackingWriter) Write(p []byte) (int, error) {
	if ew.err != nil {
		return 0, ew.err
	}
	n, err := ew.w.Write(p)
	if err != nil {
		ew.err = err
	}
	return n, err
}

// WriteKvxResult renders data through opts while ensuring:
//   - -o quiet suppresses all output and returns nil
//   - scalar and scalar-slice results (including after -w/-e CEL evaluation) emit
//     bare plain-text lines with zero borders or headers in non-structured modes
//   - underlying io.Writer errors on non-TTY streams are surfaced to callers
func WriteKvxResult(opts *kvx.OutputOptions, data any) error {
	if opts == nil || kvx.IsQuietFormat(opts.Format) {
		return nil
	}

	effective := *opts
	var tracker *errTrackingWriter
	if effective.IOStreams != nil && effective.IOStreams.Out != nil && !kvx.IsTerminal(effective.IOStreams.Out) {
		tracker = &errTrackingWriter{w: effective.IOStreams.Out}
		streamsCopy := *effective.IOStreams
		streamsCopy.Out = tracker
		effective.IOStreams = &streamsCopy
	}

	plainScalarEligible := !effective.Interactive &&
		!kvx.IsStructuredFormat(effective.Format) &&
		effective.Format != kvx.OutputFormatTest &&
		effective.Format != kvx.OutputFormatTree &&
		effective.Format != kvx.OutputFormatCard &&
		effective.Format != kvx.OutputFormatGraph
	allowEmptyInterfaceSlice := kvx.IsAutoFormat(effective.Format) ||
		effective.Format == kvx.OutputFormatText

	if plainScalarEligible && (effective.Where != "" || effective.Expression != "") && effective.IOStreams != nil && effective.IOStreams.Out != nil {
		normData, err := loader.NormalizeValue(data)
		if err != nil {
			return err
		}
		if effective.Where != "" {
			if slice, ok := normData.([]any); ok {
				normData, err = kvx.FilterSliceWhere(effective.Where, slice, nil)
				if err != nil {
					return err
				}
			}
			effective.Where = ""
		}
		evaluated := normData
		if effective.Expression != "" {
			ctx := effective.Ctx
			if ctx == nil {
				ctx = context.Background()
			}
			evaluated, err = kvx.EvaluateExpression(ctx, effective.Expression, normData)
			if err != nil {
				return fmt.Errorf("expression evaluation failed: %w", err)
			}
			effective.Expression = ""
			effective.DisplaySchema = nil
			effective.DisplaySchemaJSON = nil
			effective.SchemaJSON = nil
			effective.GroupBy = ""
			effective.SummaryFooter = ""
			effective.ColumnOrder = nil
			effective.ColumnHints = nil
		}
		if written, wErr := writePlainScalars(effective.IOStreams.Out, evaluated, allowEmptyInterfaceSlice); written {
			if wErr != nil {
				return fmt.Errorf("writing output: %w", wErr)
			}
			return nil
		}
		if err := effective.Write(evaluated); err != nil {
			return err
		}
		if tracker != nil && tracker.err != nil {
			return fmt.Errorf("writing output: %w", tracker.err)
		}
		return nil
	}

	if plainScalarEligible && effective.Expression == "" && effective.Where == "" && effective.IOStreams != nil && effective.IOStreams.Out != nil {
		if written, wErr := writePlainScalars(effective.IOStreams.Out, data, allowEmptyInterfaceSlice); written {
			if wErr != nil {
				return fmt.Errorf("writing output: %w", wErr)
			}
			return nil
		}
	}

	if err := effective.Write(data); err != nil {
		return err
	}
	if tracker != nil && tracker.err != nil {
		return fmt.Errorf("writing output: %w", tracker.err)
	}
	return nil
}

func isScalarValue(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return true
		}
		rv = rv.Elem()
	}
	switch rv.Kind() { //nolint:exhaustive // only scalar reflect kinds render as plain text
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}

// IsPlainScalarOrSlice reports whether v renders as bare plain-text lines in
// WriteKvxResult (a scalar value or a non-byte slice/array whose elements are
// all scalars). Empty interface slices qualify only when allowEmptyInterfaceSlice
// is true.
func IsPlainScalarOrSlice(v any, allowEmptyInterfaceSlice bool) bool {
	if isScalarValue(v) {
		return true
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		if rv.IsNil() {
			return false
		}
		rv = rv.Elem()
	}
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return false
	}
	// Byte slices are raw buffers, not scalar lists.
	if rv.Type().Elem().Kind() == reflect.Uint8 {
		return false
	}
	if rv.Len() == 0 {
		elemKind := rv.Type().Elem().Kind()
		return isScalarKind(elemKind) || (allowEmptyInterfaceSlice && elemKind == reflect.Interface)
	}
	for i := range rv.Len() {
		if !isScalarValue(rv.Index(i).Interface()) {
			return false
		}
	}
	return true
}

func writePlainScalars(out io.Writer, v any, allowEmptyInterfaceSlice bool) (bool, error) {
	if !IsPlainScalarOrSlice(v, allowEmptyInterfaceSlice) {
		return false, nil
	}
	if isScalarValue(v) {
		_, err := fmt.Fprintln(out, v)
		return true, err
	}
	rv := reflect.ValueOf(v)
	for rv.Kind() == reflect.Pointer || rv.Kind() == reflect.Interface {
		rv = rv.Elem()
	}
	for i := range rv.Len() {
		if _, err := fmt.Fprintln(out, rv.Index(i).Interface()); err != nil {
			return true, err
		}
	}
	return true, nil
}

func isScalarKind(k reflect.Kind) bool {
	switch k { //nolint:exhaustive // only scalar kinds return true
	case reflect.String, reflect.Bool,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	default:
		return false
	}
}
