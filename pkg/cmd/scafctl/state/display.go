// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package state

import (
	_ "embed"
	"fmt"
	"os"
	"reflect"
	"sort"
	"strings"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/state"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

//go:embed state_show_schema.json
var stateShowSchema []byte

// summaryTimeFormat is the timestamp layout used in the summary header. It is a
// UTC RFC3339-style layout without sub-second precision.
const (
	summaryTimeFormat   = "2006-01-02T15:04:05Z"
	fingerprintsSection = "fingerprints"
)

func stateShowColumnHints() map[string]tui.ColumnHint {
	return map[string]tui.ColumnHint{
		"field":     {DisplayName: "Field"},
		"key":       {DisplayName: "Key"},
		"value":     {DisplayName: "Value"},
		"type":      {DisplayName: "Type"},
		"immutable": {DisplayName: "Immutable"},
		"createdAt": {DisplayName: "Created At"},
		"hash":      {DisplayName: "Hash"},
		"updatedAt": {DisplayName: "Updated At"},
	}
}

// loadStateForDisplay resolves and loads a state file for read-only display
// commands (list, show). It validates the path, verifies the file exists, and
// returns the parsed Data. Errors are written to w and wrapped with an exit
// code so callers can simply return them.
func loadStateForDisplay(w *writer.Writer, path string) (*state.Data, error) {
	if path == "" {
		err := fmt.Errorf("--path is required")
		w.Errorf("%v", err)
		return nil, exitcode.WithCode(err, exitcode.InvalidInput)
	}

	cwd, err := os.Getwd()
	if err != nil {
		err = fmt.Errorf("cannot determine working directory: %w", err)
		w.Errorf("%v", err)
		return nil, exitcode.WithCode(err, exitcode.GeneralError)
	}

	resolved, err := state.ResolveStatePath(path, cwd)
	if err != nil {
		w.Errorf("%v", err)
		return nil, exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if _, statErr := os.Stat(resolved); os.IsNotExist(statErr) {
		err := fmt.Errorf("state file not found: %s", resolved)
		w.Errorf("%v", err)
		return nil, exitcode.WithCode(err, exitcode.FileNotFound)
	}

	sd, err := state.LoadFromFile(path, cwd)
	if err != nil {
		err = fmt.Errorf("failed to load state: %w", err)
		w.Errorf("%v", err)
		return nil, exitcode.WithCode(err, exitcode.GeneralError)
	}
	return sd, nil
}

// wantsCardView reports whether the full state display should render the
// x-kvx-detail card layout (unfiltered non-interactive -o auto only). Explicit
// non-auto formats (-o table, -o list, -o text, -o json, -o yaml, -o tree,
// -o quiet), interactive mode (-i), and CEL filters (-e/-w) operate on the
// raw normalized state document instead.
func wantsCardView(f *flags.KvxOutputFlags, format kvx.OutputFormat) bool {
	return kvx.IsAutoFormat(format) && !f.Interactive && f.Expression == "" && f.Where == ""
}

// wantsStructuredOutput reports whether list output should operate on the
// normalized resolvers map rather than the flat human resolvers table.
func wantsStructuredOutput(f *flags.KvxOutputFlags, format kvx.OutputFormat) bool {
	return f.Interactive || kvx.IsStructuredFormat(format) ||
		kvx.IsDiagramFormat(format) || format == kvx.OutputFormatQuiet ||
		f.Expression != "" || f.Where != ""
}

// writeFullView renders the entire state document as a single cohesive
// x-kvx-detail multi-section card (inline summary + populated table sections).
func writeFullView(w *writer.Writer, kvxOpts *kvx.OutputOptions, sd *state.Data, quiet bool) error {
	view := state.BuildListView(sd)

	if view.EntryCount() == 0 && !quiet {
		w.Warning("State file has no parameters, persisted resolvers, or fingerprints stored")
	}

	doc := buildStateShowDocument(sd, view)
	cardOpts := *kvxOpts
	cardOpts.DisplaySchemaJSON = stateShowSchema
	cardOpts.ColumnHints = stateShowColumnHints()
	return cardOpts.Write(doc)
}

// buildStateShowDocument projects state Data and its ListView into a single
// root map consumed by state_show_schema.json. Empty sections and blank fields
// are omitted so narrow terminals never render empty headings or blank dumps.
func buildStateShowDocument(sd *state.Data, view *state.ListView) map[string]any {
	s := sd.Summarize()
	solution := s.Solution
	if solution == "" {
		solution = "(unnamed)"
	}
	version := s.Version
	if version == "" {
		version = "-"
	}
	updated := "never"
	if !s.LastUpdated.IsZero() {
		updated = s.LastUpdated.UTC().Format(summaryTimeFormat)
	}

	doc := map[string]any{
		"title":   fmt.Sprintf("%s@%s", solution, version),
		"schema":  fmt.Sprintf("schema v%d", s.SchemaVersion),
		"updated": fmt.Sprintf("updated %s", updated),
		"counts": fmt.Sprintf("%d parameters, %d resolvers, %d fingerprints",
			s.ParameterCount, s.ResolverCount, s.FingerprintCount),
	}

	for i := range view.Sections {
		sec := view.Sections[i]
		if sec.Name == state.SectionNameOverview {
			continue
		}
		switch sec.Kind {
		case state.SectionKindRows:
			if len(sec.Rows) > 0 {
				if sec.Name == fingerprintsSection {
					doc[sec.Name] = projectFingerprintRows(sec.Rows)
				} else {
					doc[sec.Name] = sec.Rows
				}
			}
		default:
			if rows := nonEmptyFieldRows(sec.Fields); len(rows) > 0 {
				doc[sec.Name] = rows
			}
		}
	}

	return doc
}

func nonEmptyFieldRows(fields map[string]any) []map[string]any {
	if len(fields) == 0 {
		return nil
	}
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	rows := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		v := fields[k]
		if isEmptyDisplayValue(v) {
			continue
		}
		rows = append(rows, map[string]any{
			"field": k,
			"value": formatDisplayValue(v),
		})
	}
	return rows
}

func projectFingerprintRows(rows []map[string]any) []map[string]any {
	projected := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		out := map[string]any{
			"key":  row["key"],
			"hash": row["value"],
		}
		if updatedAt, ok := row["updatedAt"]; ok && !isEmptyDisplayValue(updatedAt) {
			out["updatedAt"] = updatedAt
		}
		projected = append(projected, out)
	}
	return projected
}

func formatDisplayValue(v any) any {
	switch val := v.(type) {
	case state.Runtime:
		return formatRuntime(val)
	case *state.Runtime:
		if val == nil {
			return ""
		}
		return formatRuntime(*val)
	default:
		return v
	}
}

func formatRuntime(rt state.Runtime) string {
	var parts []string
	if rt.Engine.Name != "" || rt.Engine.Version != "" {
		parts = append(parts, fmt.Sprintf("engine %s@%s", rt.Engine.Name, rt.Engine.Version))
	}
	if rt.CLI.Name != "" || rt.CLI.Version != "" {
		parts = append(parts, fmt.Sprintf("cli %s@%s", rt.CLI.Name, rt.CLI.Version))
	}
	return strings.Join(parts, ", ")
}

func isEmptyDisplayValue(v any) bool {
	if v == nil {
		return true
	}
	switch val := v.(type) {
	case string:
		return strings.TrimSpace(val) == ""
	case map[string]any:
		return len(val) == 0
	case map[string]string:
		return len(val) == 0
	case []any:
		return len(val) == 0
	case []string:
		return len(val) == 0
	default:
		rv := reflect.ValueOf(v)
		k := rv.Kind()
		if k == reflect.Pointer {
			if rv.IsNil() {
				return true
			}
			return isEmptyDisplayValue(rv.Elem().Interface())
		}
		if k == reflect.Struct {
			return rv.IsZero()
		}
		if k == reflect.Map || k == reflect.Slice {
			return rv.Len() == 0
		}
		return false
	}
}

// scopeToSection extracts a single top-level section from the normalized state
// map. It returns the section subtree when present, or an empty map when the
// normalized value is not a map or the key is absent (so structured output and
// CEL filters operate on a well-defined, non-nil value).
func scopeToSection(normalized any, section string) any {
	m, ok := normalized.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	if v, present := m[section]; present {
		return v
	}
	return map[string]any{}
}
