// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	_ "embed"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/statusrows"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/metrics"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"golang.org/x/sync/errgroup"
)

//go:embed auth_status_schema.json
var authStatusDisplaySchema []byte

//go:embed auth_status_detail_schema.json
var authStatusDetailSchema []byte

// authStatusSchema controls table column display. Columns in the "required"
// array resist truncation in table view. Fields marked "deprecated" are hidden
// in table output but still included in json/yaml. Property declaration order
// sets priority tiebreakers (first declared = highest base priority).
var authStatusSchema = []byte(`{
	"type": "array",
	"items": {
		"type": "object",
		"required": ["handler", "status"],
		"properties": {
			"handler":        { "type": "string", "title": "Handler", "maxLength": 16 },
			"kind":           { "type": "string", "title": "Kind", "maxLength": 10 },
			"status":         { "type": "string", "title": "Status", "maxLength": 22, "x-kvx-format": "status" },
			"flow":           { "type": "string", "title": "Flow", "enum": ["device_code", "interactive", "service_principal", "workload_identity", "pat", "gcloud_adc", "github_app", "client_credentials", "token"] },
			"user":           { "type": "string", "title": "User", "maxLength": 30 },
			"expiresIn":      { "type": "string", "title": "Expires", "maxLength": 10 },
			"profile":        { "type": "string", "title": "Profile", "maxLength": 60 },
			"type":           { "type": "string", "deprecated": true },
			"displayName":    { "type": "string", "deprecated": true },
			"email":          { "type": "string", "deprecated": true },
			"username":       { "type": "string", "deprecated": true },
			"authenticated":  { "type": "boolean", "deprecated": true },
			"identityType":   { "type": "string", "deprecated": true },
			"clientId":       { "type": "string", "deprecated": true },
			"tokenFile":      { "type": "string", "deprecated": true },
			"name":           { "type": "string", "deprecated": true },
			"tenantId":       { "type": "string", "deprecated": true },
			"expiresAt":      { "type": "string", "deprecated": true },
			"lastRefresh":    { "type": "string", "deprecated": true },
			"scopes":         { "type": "array", "deprecated": true },
			"cachedTokens":   { "type": "integer", "deprecated": true },
			"hint":           { "type": "string", "deprecated": true },
			"_expiresAtTime": { "type": "string", "deprecated": true }
		}
	}
}`)

// Column width and priority hints tailored for the "Auth Handlers" section table
// so standard ~90-120 column terminals render a bordered table rather than
// collapsing into per-row key/value blocks.
const (
	authHandlerProfileMaxWidth        = 20
	authHandlerClusterProfileMaxWidth = 60
	authHandlerUserMinWidth           = 14
	authHandlerFlowMaxWidth           = 14
	authHandlerProfilePriority        = 5
	authHandlerUserPriority           = 10
	authHandlerFlowPriority           = 15
)

// authHandlerColumnHints builds programmatic ColumnHints for the "Auth Handlers"
// table section: hides the redundant "kind" ("auth") column, marks "handler"
// and "status" required with top priorities so 80-column priority elision keeps
// core columns, caps "flow" and default "profile" widths (preserving the wider
// cap when cluster-scoped or registry source rows are present), and marks
// "user" as Flex.
func authHandlerColumnHints(wideProfile bool) map[string]tui.ColumnHint {
	profileMaxWidth := authHandlerProfileMaxWidth
	if wideProfile {
		profileMaxWidth = authHandlerClusterProfileMaxWidth
	}
	return map[string]tui.ColumnHint{
		"handler":   {DisplayName: "Handler", MaxWidth: 48, Priority: 25, Required: true},
		"status":    {DisplayName: "Status", MaxWidth: 22, Format: "status", Priority: 20, Required: true},
		"kind":      {Hidden: true},
		"profile":   {DisplayName: "Profile", MaxWidth: profileMaxWidth, Priority: authHandlerProfilePriority},
		"user":      {DisplayName: "User", MaxWidth: authHandlerUserMinWidth, Flex: true, Priority: authHandlerUserPriority},
		"flow":      {DisplayName: "Flow", MaxWidth: authHandlerFlowMaxWidth, Priority: authHandlerFlowPriority},
		"expiresIn": {DisplayName: "Expires", MaxWidth: 10, Priority: 12},
	}
}

// buildAuthStatusDetailDocument assembles a single cohesive root object for
// rendering auth status through auth_status_detail_schema.json (FormatCard),
// projecting each section's rows to its display columns, omitting all-empty
// optional columns, dropping lower-priority optional columns when needed, and
// wrapping overlong required cells onto continuation rows so the card stays
// bounded within maxWidth without clipping identifiers or status messages.
func buildAuthStatusDetailDocument(handlerResults, catalogResults, registryResults []map[string]any, showAll, hasClusterRows bool, maxWidth int) map[string]any {
	authCount := 0
	for _, r := range handlerResults {
		ok, _ := r["authenticated"].(bool)
		status, _ := r["status"].(string)
		if ok && status != "expired" {
			authCount++
		}
	}

	var summaryParts []string
	if len(handlerResults) > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("%d/%d authenticated", authCount, len(handlerResults)))
	}
	if showAll && len(catalogResults) > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("%d catalogs", len(catalogResults)))
	}
	if showAll && len(registryResults) > 0 {
		summaryParts = append(summaryParts, fmt.Sprintf("%d registries", len(registryResults)))
	}

	clusterScoped := hasClusterRows || hasClusterScopedRows(handlerResults)
	hints := authHandlerColumnHints(clusterScoped)
	doc := map[string]any{
		"summary": strings.Join(summaryParts, " · "),
	}
	if len(handlerResults) > 0 {
		required := map[string]bool{"handler": true, "status": true}
		dropOrder := []string{"expiresIn", "flow", "user", "profile"}
		if clusterScoped || hasDistinguishingProfiles(handlerResults) {
			required["profile"] = true
			dropOrder = []string{"expiresIn", "flow", "user"}
		}
		doc["handlers"] = projectStatusRows(
			handlerResults,
			[]string{"handler", "profile", "status", "user", "flow", "expiresIn"},
			required,
			dropOrder,
			hints,
			maxWidth,
		)
	}
	if showAll && len(catalogResults) > 0 {
		doc["catalogs"] = projectStatusRows(
			catalogResults,
			[]string{"handler", "status"},
			map[string]bool{"handler": true, "status": true},
			nil,
			hints,
			maxWidth,
		)
	}
	if showAll && len(registryResults) > 0 {
		// Keep handler, user (when non-empty), and profile (source + path) visible
		// rather than dropping columns; fitDetailTableColumns wraps long paths.
		doc["registryCredentials"] = projectStatusRows(
			registryResults,
			[]string{"handler", "user", "profile"},
			map[string]bool{"handler": true},
			nil,
			hints,
			maxWidth,
		)
	}
	return doc
}

// hasDistinguishingProfiles reports whether the profile column carries session
// identity that distinguishes rows (repeated handler entries or cluster-scoped
// sessions) and therefore must never be dropped on narrow terminals.
func hasDistinguishingProfiles(rows []map[string]any) bool {
	if hasClusterScopedRows(rows) {
		return true
	}
	seen := make(map[string]bool, len(rows))
	for _, r := range rows {
		name := strings.TrimSpace(fmt.Sprint(r["handler"]))
		if name == "" {
			continue
		}
		if seen[name] {
			return true
		}
		seen[name] = true
	}
	return false
}

// projectStatusRows projects rows to only the specified columns, omitting
// non-required columns whose values are blank across every row, dropping
// optional columns in dropOrder when the table exceeds the detail card width
// budget, and wrapping overlong required cells across continuation rows so
// every row stays cleanly inside the card width without truncation.
func projectStatusRows(
	rows []map[string]any,
	cols []string,
	required map[string]bool,
	dropOrder []string,
	hints map[string]tui.ColumnHint,
	maxWidth int,
) []map[string]any {
	activeCols := make([]string, 0, len(cols))
	for _, col := range cols {
		if required[col] {
			activeCols = append(activeCols, col)
			continue
		}
		for _, r := range rows {
			if s := strings.TrimSpace(fmt.Sprint(r[col])); r[col] != nil && s != "" {
				activeCols = append(activeCols, col)
				break
			}
		}
	}

	// Reserve 4 columns for bordered card chrome ("│ " + " │") matching kvx's
	// RenderDetailCard inner content width calculation.
	const cardChromeOverhead = 4
	var colLimits map[string]int
	if budget := maxWidth - cardChromeOverhead; maxWidth > 0 && budget > 0 {
		activeCols, colLimits = fitDetailTableColumns(rows, activeCols, dropOrder, hints, budget)
	}

	projected := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		wrapped := make(map[string][]string, len(activeCols))
		maxLines := 1
		for _, col := range activeCols {
			val := ""
			if v, ok := r[col]; ok && v != nil {
				val = normalizeCellText(fmt.Sprint(v))
			}
			lines := []string{val}
			if limit := colLimits[col]; limit > 0 && lipgloss.Width(val) > limit {
				lines = wrapCellLines(val, limit)
			}
			if len(lines) > maxLines {
				maxLines = len(lines)
			}
			wrapped[col] = lines
		}
		for lineIdx := range maxLines {
			row := make(map[string]any, len(activeCols))
			for _, col := range activeCols {
				lines := wrapped[col]
				if lineIdx < len(lines) {
					row[col] = lines[lineIdx]
				} else {
					row[col] = ""
				}
			}
			projected = append(projected, row)
		}
	}
	return projected
}

func fitDetailTableColumns(
	rows []map[string]any,
	activeCols []string,
	dropOrder []string,
	hints map[string]tui.ColumnHint,
	budget int,
) ([]string, map[string]int) {
	headerWidths := make(map[string]int, len(activeCols))
	colWidths := make(map[string]int, len(activeCols))
	for _, col := range activeCols {
		h := hints[col]
		header := h.DisplayName
		if header == "" {
			header = col
		}
		hw := lipgloss.Width(header)
		headerWidths[col] = hw
		w := hw
		for _, r := range rows {
			if v, ok := r[col]; ok && v != nil {
				if cw := lipgloss.Width(normalizeCellText(fmt.Sprint(v))); cw > w {
					w = cw
				}
			}
		}
		colWidths[col] = w
	}

	tableWidth := func(cols []string) int {
		if len(cols) == 0 {
			return 0
		}
		total := 2 * (len(cols) - 1) // 2-space column gap in kvx detail tables
		for _, c := range cols {
			total += colWidths[c]
		}
		return total
	}

	kept := append([]string(nil), activeCols...)
	for _, drop := range dropOrder {
		if tableWidth(kept) <= budget {
			break
		}
		filtered := kept[:0]
		for _, c := range kept {
			if c != drop {
				filtered = append(filtered, c)
			}
		}
		kept = filtered
	}

	// If required columns still exceed budget (e.g. a long status message or
	// cluster profile on an 80-col terminal), shrink the widest column(s) down
	// to fit budget so projectStatusRows wraps overlong cells onto continuation
	// rows instead of overflowing or abandoning the card.
	for excess := tableWidth(kept) - budget; excess > 0; excess-- {
		maxCol := ""
		maxW := 0
		for _, c := range kept {
			floor := max(headerWidths[c], 3)
			if colWidths[c] > floor && colWidths[c] > maxW {
				maxCol = c
				maxW = colWidths[c]
			}
		}
		if maxCol == "" {
			for _, c := range kept {
				if colWidths[c] > 3 && colWidths[c] > maxW {
					maxCol = c
					maxW = colWidths[c]
				}
			}
		}
		if maxCol == "" {
			break
		}
		colWidths[maxCol]--
	}

	limits := make(map[string]int, len(kept))
	for _, c := range kept {
		limits[c] = colWidths[c]
	}
	return kept, limits
}

// normalizeCellText flattens embedded line breaks into single spaces before
// measuring or wrapping inline table cells so multiline auth reasons never
// under-report display width or leak literal escape sequences.
func normalizeCellText(s string) string {
	if strings.ContainsAny(s, "\r\n") {
		return strings.Join(strings.Fields(s), " ")
	}
	return s
}

// wrapCellLines splits s into lines of at most width terminal display columns,
// preferring whitespace boundaries and hard-breaking single tokens that exceed width.
func wrapCellLines(s string, width int) []string {
	if width <= 0 || lipgloss.Width(s) <= width {
		return []string{s}
	}
	words := strings.Fields(s)
	if len(words) == 0 {
		return []string{""}
	}
	var lines []string
	current := ""
	currentW := 0
	for _, word := range words {
		wordW := lipgloss.Width(word)
		if wordW > width {
			if current != "" {
				lines = append(lines, current)
				current = ""
				currentW = 0
			}
			var chunk strings.Builder
			chunkW := 0
			for _, r := range word {
				rw := lipgloss.Width(string(r))
				if chunkW > 0 && chunkW+rw > width {
					lines = append(lines, chunk.String())
					chunk.Reset()
					chunkW = 0
				}
				chunk.WriteRune(r)
				chunkW += rw
			}
			if chunk.Len() > 0 {
				current = chunk.String()
				currentW = chunkW
			}
			continue
		}
		if current == "" {
			current = word
			currentW = wordW
			continue
		}
		if currentW+1+wordW > width {
			lines = append(lines, current)
			current = word
			currentW = wordW
		} else {
			current += " " + word
			currentW += 1 + wordW
		}
	}
	if current != "" {
		lines = append(lines, current)
	}
	return lines
}

// hasClusterScopedRows reports whether any row represents a per-cluster session
// (either tagged by expandInstanceRows or formatted as "<profile> / <cluster>").
func hasClusterScopedRows(rows []map[string]any) bool {
	for _, r := range rows {
		if scoped, ok := r["_clusterScoped"].(bool); ok && scoped {
			return true
		}
		if p, ok := r["profile"].(string); ok && strings.Contains(p, " / ") {
			return true
		}
	}
	return false
}

// CommandStatus creates the 'auth status' command.
func CommandStatus(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	binName := resolveBinaryName(cliParams)
	var outputFlags flags.KvxOutputFlags
	outputFlags.AppName = binName
	var exitCodeFlag bool
	var warnWithin time.Duration
	var profile string
	var showAll bool

	cmd := &cobra.Command{
		Use:   "status [handler]",
		Short: "Show authentication status",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Show the current authentication status for auth handlers.

			If no handler is specified, shows status for all active handlers (or lists
			available handlers when none are installed yet).
			Use --all to also include unauthenticated secondary profile, catalog, and
			registry credential rows.

			Interactive mode (-i) launches a TUI for exploring auth status and
			automatically includes all sections (handlers, catalogs, registry
			credentials) without requiring --all.

			Use --exit-code to make the command exit non-zero when any handler
			is not authenticated — useful for scripting and health checks.

			Examples:
			  # Show all auth handler status
			  scafctl auth status

			  # Include catalog and registry credentials
			  scafctl auth status --all

			  # Interactive TUI with all sections
			  scafctl auth status -i

			  # Show Entra auth status
			  scafctl auth status entra

			  # Show GitHub auth status
			  scafctl auth status github

			  # Show GCP auth status
			  scafctl auth status gcp

			  # Output as JSON
			  scafctl auth status -o json

			  # Exit non-zero if not authenticated (for scripts)
			  scafctl auth status entra --exit-code

			  # Exit non-zero if any token expires within 10 minutes (pre-flight check)
			  scafctl auth status --warn-within 10m
		`), settings.CliBinaryName, binName),
		SilenceUsage: true,
		Args:         cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}

			if cliParams != nil {
				if _, ok := settings.FromContext(ctx); !ok {
					ctx = settings.IntoContext(ctx, cliParams)
				}
			}
			effectiveBin := binName
			if cliParams == nil || cliParams.BinaryName == "" {
				effectiveBin = settings.BinaryNameFromContext(ctx)
			}

			// Resolve effective profile: per-command --profile > global --auth-profile > config activeProfile.
			ctx, _, profileExplicit, err := resolveCommandProfile(ctx, cmd, profile)
			if err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			handlers := listActiveHandlers(ctx, effectiveBin)
			var results []map[string]any
			var warnings []string

			if len(args) > 0 {
				handlerName := args[0]
				if err := validateHandlerName(ctx, handlerName); err != nil {
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.InvalidInput)
				}
				handlers = []string{handlerName}
			}

			if !profileExplicit {
				// No explicit profile — expand all known profiles per handler.
				results, warnings = expandProfileStatuses(ctx, cliParams, handlers)
			} else {
				results, warnings = queryHandlerStatuses(ctx, cliParams, handlers, true)
			}

			for _, warn := range warnings {
				w.Warningf("%s", warn)
			}

			// In interactive mode, show all sections by default -- the TUI lets
			// users filter/explore freely so there is no reason to hide data.
			effectiveShowAll := showAll || outputFlags.Interactive

			// Collect catalog and registry data when all sections are shown.
			var catalogResults, registryResults []map[string]any
			if len(args) == 0 && effectiveShowAll {
				catalogResults = appendCatalogStatus(ctx, cliParams, nil)
				registryResults = appendRegistryCredentials(effectiveBin)
			}

			if len(results) == 0 && len(catalogResults) == 0 && len(registryResults) == 0 {
				return handleEmptyAuthStatus(ctx, w, cliParams, ioStreams, &outputFlags, args, handlers, effectiveBin, effectiveShowAll, exitCodeFlag)
			}

			// Filter secondary unauthenticated profile rows per handler unless --all / interactive is set.
			handlerResults := results
			if !effectiveShowAll && len(args) == 0 {
				handlerResults = filterDefaultHandlerRows(ctx, results)
			}

			// If --exit-code is set, return non-zero when any handler is not authenticated.
			if exitCodeFlag {
				for _, r := range results {
					if authenticated, ok := r["authenticated"].(bool); ok && !authenticated {
						err := fmt.Errorf("one or more auth handlers are not authenticated")
						return exitcode.WithCode(err, exitcode.GeneralError)
					}
				}
			}

			// If --warn-within is set, return non-zero when any authenticated handler's
			// token expires within the given window.
			if warnWithin > 0 {
				for _, r := range results {
					authenticated, _ := r["authenticated"].(bool)
					if !authenticated {
						continue
					}
					if expiresAt, ok := r["_expiresAtTime"].(time.Time); ok && isValidExpiryTime(expiresAt) {
						if time.Until(expiresAt) < warnWithin {
							err := fmt.Errorf("one or more tokens expire within %s", warnWithin)
							w.WarnStderrf("%v", err)
							return exitcode.WithCode(err, exitcode.GeneralError)
						}
					}
				}
			}

			hasClusterRows := hasClusterScopedRows(handlerResults)
			wideProfiles := hasClusterRows || (effectiveShowAll && len(registryResults) > 0)

			// Remove internal fields (prefixed with _) before output rendering.
			for _, r := range results {
				for k := range r {
					if strings.HasPrefix(k, "_") {
						delete(r, k)
					}
				}
			}

			// Structured, filtered, quiet, tree, and interactive output: combine all
			// groups into one dataset so section headers never leak into non-sectioned
			// output or repeat CEL evaluation per section.
			noColor := cliParams != nil && cliParams.NoColor
			format := kvx.OutputFormat(outputFlags.Output)
			useUnified := kvx.IsStructuredFormat(format) ||
				kvx.IsDiagramFormat(format) ||
				format == kvx.OutputFormatQuiet ||
				outputFlags.Interactive ||
				outputFlags.Expression != "" ||
				outputFlags.Where != ""
			switch {
			case useUnified:
				all := make([]map[string]any, 0, len(handlerResults)+len(catalogResults)+len(registryResults))
				all = append(all, handlerResults...)
				if effectiveShowAll {
					all = append(all, catalogResults...)
					all = append(all, registryResults...)
				}
				outputOpts := buildUnifiedStatusOutputOptions(ctx, cliParams, ioStreams, &outputFlags, effectiveBin, effectiveShowAll, wideProfiles)
				if err := outputOpts.Write(all); err != nil {
					return err
				}
			case kvx.IsAutoFormat(format):
				// Auto mode: emit one cohesive multi-section x-kvx-detail card
				// (inline overview + bounded table sections) with no manual
				// section headers or repeated kvx.Write calls. Detect terminal
				// width the same way kvx's card renderer does (stdout/stderr/stdin
				// and COLUMNS, falling back to 120) so piped stdout with a narrow
				// stderr terminal never over-budgets columns.
				cardWidth, _ := tui.DetectTerminalSize()
				if cardWidth <= 0 {
					cardWidth = 120
				}
				doc := buildAuthStatusDetailDocument(handlerResults, catalogResults, registryResults, effectiveShowAll, hasClusterRows, cardWidth)
				cardOpts := flags.ToKvxOutputOptions(&outputFlags,
					kvx.WithIOStreams(ioStreams),
					kvx.WithOutputContext(ctx),
					kvx.WithOutputNoColor(noColor),
					kvx.WithOutputDimensions(cardWidth, 0),
					kvx.WithOutputDisplaySchemaJSON(authStatusDetailSchema),
					kvx.WithOutputColumnHints(authHandlerColumnHints(wideProfiles)),
				)
				if err := cardOpts.Write(doc); err != nil {
					return err
				}
			default:
				// Explicit table/list/text formats: render the combined flat rows
				// with bounded column hints and required primary columns.
				all := make([]map[string]any, 0, len(handlerResults)+len(catalogResults)+len(registryResults))
				all = append(all, handlerResults...)
				if effectiveShowAll {
					all = append(all, catalogResults...)
					all = append(all, registryResults...)
				}
				hints := authHandlerColumnHints(wideProfiles)
				colOrder := []string{"handler", "profile", "status", "user", "flow", "expiresIn"}
				if effectiveShowAll {
					delete(hints, "kind")
					colOrder = []string{"handler", "kind", "profile", "status", "user", "flow", "expiresIn"}
				}
				tableOpts := flags.ToKvxOutputOptions(&outputFlags,
					kvx.WithIOStreams(ioStreams),
					kvx.WithOutputContext(ctx),
					kvx.WithOutputNoColor(noColor),
					kvx.WithOutputColumnOrder(colOrder),
					kvx.WithOutputSchemaJSON(authStatusSchema),
					kvx.WithOutputColumnHints(hints),
				)
				if err := tableOpts.Write(all); err != nil {
					return err
				}
			}

			return nil
		},
	}

	flags.AddKvxOutputFlagsToStruct(cmd, &outputFlags)
	cmd.Flags().BoolVar(&exitCodeFlag, "exit-code", false, "Exit non-zero if any handler is not authenticated (useful for scripting)")
	cmd.Flags().DurationVar(&warnWithin, "warn-within", 0, "Exit non-zero if any authenticated handler's token expires within this duration (e.g. 10m, 1h)")
	cmd.Flags().StringVar(&profile, "profile", "", "Show status for a specific named profile")
	cmd.Flags().BoolVar(&showAll, "all", false, "Include unauthenticated secondary profile, catalog, and registry credential rows")
	return cmd
}

func buildUnifiedStatusOutputOptions(
	ctx context.Context,
	cliParams *settings.Run,
	ioStreams *terminal.IOStreams,
	outputFlags *flags.KvxOutputFlags,
	binName string,
	effectiveShowAll, wideProfiles bool,
) *kvx.OutputOptions {
	noColor := cliParams != nil && cliParams.NoColor
	format := kvx.OutputFormat(outputFlags.Output)
	kvxOpts := []kvx.OutputOption{
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(binName + " auth status"),
		kvx.WithOutputColumnOrder([]string{"handler", "kind", "status", "flow", "user", "expiresIn", "profile"}),
		kvx.WithOutputSchemaJSON(authStatusSchema),
		kvx.WithOutputDisplaySchemaJSON(authStatusDisplaySchema),
	}
	if !outputFlags.Interactive && !kvx.IsStructuredFormat(format) {
		hints := authHandlerColumnHints(wideProfiles)
		if effectiveShowAll {
			delete(hints, "kind")
		}
		kvxOpts = append(kvxOpts, kvx.WithOutputColumnHints(hints))
	}
	outputOpts := flags.ToKvxOutputOptions(outputFlags, kvxOpts...)
	if kvx.IsStructuredFormat(outputOpts.Format) {
		outputOpts.Interactive = false
	}
	return outputOpts
}

func handleEmptyAuthStatus(
	ctx context.Context,
	w *writer.Writer,
	cliParams *settings.Run,
	ioStreams *terminal.IOStreams,
	outputFlags *flags.KvxOutputFlags,
	args, handlers []string,
	binName string,
	effectiveShowAll, exitCodeFlag bool,
) error {
	if len(args) == 0 && len(handlers) == 0 {
		if known := listKnownHandlers(ctx); len(known) > 0 {
			outputOpts := buildUnifiedStatusOutputOptions(ctx, cliParams, ioStreams, outputFlags, binName, effectiveShowAll, false)
			if kvx.IsStructuredFormat(outputOpts.Format) ||
				kvx.IsQuietFormat(outputOpts.Format) ||
				outputOpts.Format == kvx.OutputFormatTest ||
				outputFlags.Interactive ||
				outputFlags.Expression != "" ||
				outputFlags.Where != "" {
				if err := outputOpts.Write([]map[string]any{}); err != nil {
					return err
				}
			} else {
				invPrefix := binName
				if cliParams != nil && len(cliParams.CommandPrefix) > 0 {
					invPrefix = settings.InvocationPrefix(binName, cliParams.CommandPrefix)
				}
				w.EmptyState(
					"No active authentication sessions.",
					fmt.Sprintf("Available handlers: %s -- run '%s auth login <handler>' to sign in.", strings.Join(known, ", "), invPrefix),
				)
			}
			if exitCodeFlag {
				err := fmt.Errorf("one or more auth handlers are not authenticated")
				return exitcode.WithCode(err, exitcode.GeneralError)
			}
			return nil
		}
	}

	err := fmt.Errorf("no auth handlers found")
	w.Errorf("%v", err)
	return exitcode.WithCode(err, exitcode.GeneralError)
}

// expandProfileStatuses queries all configured profiles (built-in + named) for
// each handler. When a handler has no named profiles, it is queried once with
// the default (built-in) profile.
func expandProfileStatuses(ctx context.Context, cliParams *settings.Run, handlers []string) ([]map[string]any, []string) {
	var allResults []map[string]any
	var allWarnings []string

	for _, h := range handlers {
		profiles := auth.ListConfiguredProfiles(ctx, h)
		if len(profiles) == 0 {
			r, w := queryHandlerStatuses(ctx, cliParams, []string{h}, false)
			allResults = append(allResults, r...)
			allWarnings = append(allWarnings, w...)
			continue
		}
		// Query built-in first, then named profiles (already sorted by ListConfiguredProfiles).
		allProfiles := append([]string{""}, profiles...)
		for _, p := range allProfiles {
			pCtx := auth.WithProfile(ctx, p)
			pCtx = auth.WithProfileResolved(pCtx)
			r, w := queryHandlerStatuses(pCtx, cliParams, []string{h}, true)
			allResults = append(allResults, r...)
			allWarnings = append(allWarnings, w...)
		}
	}

	return allResults, allWarnings
}

// filterDefaultHandlerRows filters expanded handler status rows for the default
// unfiltered view (no positional handler argument, without --all or -i).
// Each handler is evaluated independently in its original order:
//   - Handlers with at least one authenticated row keep all of their
//     authenticated rows and omit extra unauthenticated secondary profile rows.
//   - Handlers with zero authenticated rows keep a single representative
//     unauthenticated row so every registered or installed handler remains visible.
func filterDefaultHandlerRows(ctx context.Context, results []map[string]any) []map[string]any {
	if len(results) == 0 {
		return results
	}

	handlerOrder := make([]string, 0, len(results))
	byHandler := make(map[string][]map[string]any, len(results))
	for _, r := range results {
		h, _ := r["handler"].(string)
		if _, seen := byHandler[h]; !seen {
			handlerOrder = append(handlerOrder, h)
		}
		byHandler[h] = append(byHandler[h], r)
	}

	filtered := make([]map[string]any, 0, len(results))
	for _, h := range handlerOrder {
		rows := byHandler[h]
		var authRows []map[string]any
		for _, r := range rows {
			authenticated, _ := r["authenticated"].(bool)
			clusterScoped, _ := r["_clusterScoped"].(bool)
			if authenticated || clusterScoped {
				authRows = append(authRows, r)
			}
		}
		if len(authRows) > 0 {
			filtered = append(filtered, authRows...)
			continue
		}
		filtered = append(filtered, selectRepresentativeUnauthenticatedRow(ctx, h, rows))
	}

	return filtered
}

// selectRepresentativeUnauthenticatedRow chooses the single status row displayed
// for an unauthenticated handler in the default view: preferring the row marked
// "(active)", then the row matching ConfigActiveProfile, and falling back to the
// handler's first row.
func selectRepresentativeUnauthenticatedRow(ctx context.Context, handlerName string, rows []map[string]any) map[string]any {
	for _, r := range rows {
		if profileStr, _ := r["profile"].(string); strings.HasSuffix(profileStr, " (active)") {
			return r
		}
	}

	wantProfile := auth.DisplayProfileName(auth.ConfigActiveProfile(ctx, handlerName))
	for _, r := range rows {
		if profileStr, _ := r["profile"].(string); profileStr == wantProfile {
			return r
		}
	}

	return rows[0]
}

// queryHandlerStatuses queries all handlers for their authentication status
// concurrently using errgroup. Results are returned in the same order as the
// input handlers slice for deterministic output regardless of which handler
// responds first.
func queryHandlerStatuses(ctx context.Context, cliParams *settings.Run, handlers []string, profileExplicit bool) ([]map[string]any, []string) {
	tracer := otel.Tracer("scafctl/auth")
	ctx, span := tracer.Start(ctx, "auth.status.query_all",
		trace.WithAttributes(attribute.Int("auth.handler_count", len(handlers))))
	defer span.End()

	type indexedResult struct {
		index   int
		results []map[string]any
	}

	var (
		mu       sync.Mutex
		indexed  []indexedResult
		warnings []string
	)

	g, gCtx := errgroup.WithContext(ctx)

	for i, handlerName := range handlers {
		g.Go(func() error {
			statusStart := time.Now()

			// Resolve per-handler config profile when no explicit profile was set.
			handlerCtx := gCtx
			if !profileExplicit {
				handlerCtx, _ = withHandlerActiveProfile(handlerCtx, handlerName)
			}

			handler, err := getHandler(handlerCtx, handlerName)
			if err != nil {
				metrics.RecordAuthStatus(handlerCtx, handlerName, time.Since(statusStart).Seconds(), false)
				mu.Lock()
				warnings = append(warnings, fmt.Sprintf("Failed to initialize %s: %v", handlerName, err))
				mu.Unlock()
				return nil
			}

			st, err := handler.Status(handlerCtx)
			if err != nil {
				metrics.RecordAuthStatus(handlerCtx, handlerName, time.Since(statusStart).Seconds(), false)
				mu.Lock()
				warnings = append(warnings, fmt.Sprintf("Failed to check %s status: %v", handlerName, err))
				mu.Unlock()
				return nil
			}

			metrics.RecordAuthStatus(handlerCtx, handlerName, time.Since(statusStart).Seconds(), true)
			result := buildStatusResult(handlerCtx, cliParams, handlerName, handler, st)
			rows := expandInstanceRows(handlerCtx, handlerName, handler, st, result)

			mu.Lock()
			indexed = append(indexed, indexedResult{index: i, results: rows})
			mu.Unlock()
			return nil
		})
	}

	// errgroup never returns an error (we handle errors inline).
	_ = g.Wait()

	// Sort by original index for deterministic output order.
	sort.Slice(indexed, func(i, j int) bool {
		return indexed[i].index < indexed[j].index
	})

	results := make([]map[string]any, 0, len(indexed))
	for _, ir := range indexed {
		results = append(results, ir.results...)
	}

	return results, warnings
}

// buildStatusResult constructs the result map for a single handler status query.
func buildStatusResult(ctx context.Context, cliParams *settings.Run, handlerName string, handler auth.Handler, status *auth.Status) map[string]any {
	statusStr := "authenticated"
	if !status.Authenticated {
		if status.Reason != "" {
			statusStr = status.Reason
		} else {
			statusStr = "not authenticated"
		}
	}

	var flowStr string
	// PRIMARY: Use the Flow field from Status (SDK v0.7.0+).
	if status.Authenticated && status.Flow != "" {
		flowStr = string(status.Flow)
	}
	// FALLBACK 1: Try FlowReporter interface (built-in handlers).
	if flowStr == "" {
		if reporter, ok := handler.(auth.FlowReporter); ok && status.Authenticated {
			if f := reporter.ActiveFlow(ctx); f != "" {
				flowStr = string(f)
			}
		}
	}
	// FALLBACK 2: Use the most recent cached token's flow when neither
	// Status.Flow nor FlowReporter is available (older plugins).
	if flowStr == "" && status.Authenticated {
		if lister, ok := handler.(auth.TokenLister); ok {
			if tokens, err := lister.ListCachedTokens(ctx); err == nil && len(tokens) > 0 {
				if f := tokens[0].Flow; f != "" {
					flowStr = string(f)
				}
			}
		}
	}

	result := map[string]any{
		"handler":        handlerName,
		"displayName":    handler.DisplayName(),
		"kind":           "auth",
		"type":           "handler",
		"status":         statusStr,
		"authenticated":  status.Authenticated,
		"email":          "",
		"username":       "",
		"user":           "",
		"expiresIn":      "",
		"flow":           flowStr,
		"hint":           "",
		"identityType":   "",
		"clientId":       "",
		"tokenFile":      "",
		"name":           "",
		"tenantId":       "",
		"expiresAt":      "",
		"lastRefresh":    "",
		"scopes":         []string{},
		"cachedTokens":   0,
		"_expiresAtTime": nil,
		"profile":        auth.DisplayProfileName(auth.ProfileFromContext(ctx)),
	}

	// Mark the active profile so users know which one commands will use.
	currentProfile := auth.ProfileFromContext(ctx)
	activeProfile := auth.ConfigActiveProfile(ctx, handlerName)
	if currentProfile == activeProfile {
		if p, ok := result["profile"].(string); ok {
			result["profile"] = p + " (active)"
		}
	}

	if !status.Authenticated {
		result["hint"] = fmt.Sprintf("run '%s auth login %s' to authenticate", cliParams.BinaryName, handlerName)
	}

	if status.IdentityType != "" {
		result["identityType"] = string(status.IdentityType)
	}

	if status.ClientID != "" {
		result["clientId"] = status.ClientID
	}

	if status.IdentityType == auth.IdentityTypeWorkloadIdentity && status.TokenFile != "" {
		result["tokenFile"] = status.TokenFile
	}

	if status.Authenticated && status.Claims != nil {
		if status.Claims.Email != "" {
			result["email"] = status.Claims.Email
		}
		if status.Claims.Name != "" {
			result["name"] = status.Claims.Name
		}
		if status.Claims.Username != "" {
			result["username"] = status.Claims.Username
		}
		switch {
		case status.Claims.Email != "":
			result["user"] = status.Claims.Email
		case status.Claims.Username != "":
			result["user"] = status.Claims.Username
		case status.Claims.Name != "":
			result["user"] = status.Claims.Name
		}
		if status.TenantID != "" {
			result["tenantId"] = status.TenantID
		}
		if isValidExpiryTime(status.ExpiresAt) {
			result["expiresAt"] = status.ExpiresAt.Format(time.RFC3339)
			result["_expiresAtTime"] = status.ExpiresAt // internal: for --warn-within check
			if timeUntil := time.Until(status.ExpiresAt); timeUntil > 0 {
				result["expiresIn"] = humanDuration(timeUntil)
			}
		}
		if isValidExpiryTime(status.LastRefresh) {
			result["lastRefresh"] = status.LastRefresh.Format(time.RFC3339)
		}
	}

	if len(status.Scopes) > 0 {
		result["scopes"] = status.Scopes
	}

	if lister, ok := handler.(auth.TokenLister); ok {
		if tokens, err := lister.ListCachedTokens(ctx); err == nil {
			result["cachedTokens"] = len(tokens)
		}
	}

	return result
}

// expandInstanceRows expands a handler's base status row into one row per cached
// cluster session. The per-cluster selection, dedup, active-session, and cluster
// labeling decisions live in pkg/auth/statusrows; this adapter renders each
// selected session as a kvx display row, overloading the "profile" column with
// "<identity> / <cluster>" (identity omitted for the built-in profile) and
// marking the active session. Handlers without per-cluster sessions return the
// single base row unchanged.
func expandInstanceRows(ctx context.Context, handlerName string, handler auth.Handler, status *auth.Status, base map[string]any) []map[string]any {
	sessions := statusrows.Expand(ctx, handlerName, handler, status)
	if len(sessions) == 0 {
		return []map[string]any{base}
	}

	// Preserve a *named* auth profile (e.g. "work") alongside the cluster label so
	// identity and endpoint stay distinguishable when multiple profiles exist.
	// The built-in/default profile is omitted -- for a single-identity fleet the
	// cluster alias alone is the meaningful value (no redundant "built-in /").
	identity, _ := base["profile"].(string)
	identity = strings.TrimSpace(strings.TrimSuffix(identity, " (active)"))
	if identity == auth.BuiltinProfileName {
		identity = ""
	}

	rows := make([]map[string]any, 0, len(sessions))
	for _, s := range sessions {
		row := cloneStatusRow(base)
		row["_clusterScoped"] = true

		clusterLabel := s.ClusterLabel
		if s.Active {
			clusterLabel += " (active)"
		}
		if identity != "" {
			row["profile"] = identity + " / " + clusterLabel
		} else {
			row["profile"] = clusterLabel
		}

		tk := s.Token
		if tk.IsExpired {
			row["status"] = "expired"
			row["authenticated"] = false
		} else {
			row["status"] = "authenticated"
			row["authenticated"] = true
		}
		if tk.Flow != "" {
			row["flow"] = string(tk.Flow)
		}
		if isValidExpiryTime(tk.ExpiresAt) {
			row["expiresAt"] = tk.ExpiresAt.Format(time.RFC3339)
			row["_expiresAtTime"] = tk.ExpiresAt
			if timeUntil := time.Until(tk.ExpiresAt); timeUntil > 0 {
				row["expiresIn"] = humanDuration(timeUntil)
			} else {
				row["expiresIn"] = ""
			}
		}

		rows = append(rows, row)
	}
	return rows
}

// cloneStatusRow makes a shallow copy of a status result row so per-cluster rows
// do not alias the shared base map.
func cloneStatusRow(base map[string]any) map[string]any {
	row := make(map[string]any, len(base))
	for k, v := range base {
		row[k] = v
	}
	return row
}

// appendCatalogStatus adds a row for each remote (OCI) catalog from config,
// showing which auth handler it uses and whether that handler is authenticated.
func appendCatalogStatus(ctx context.Context, cliParams *settings.Run, results []map[string]any) []map[string]any {
	cfg := config.FromContext(ctx)
	if cfg == nil {
		return results
	}

	for _, cat := range cfg.Catalogs {
		if cat.Type != "oci" || cat.URL == "" {
			continue
		}

		registryHost, _ := catalog.ParseCatalogURL(cat.URL)

		// Determine which auth handler this catalog uses.
		handlerName := cat.AuthProvider
		if handlerName == "" {
			handlerName = catalog.InferAuthHandler(registryHost, cfg.Auth.CustomOAuth2)
		}

		var statusStr string
		displayName := cat.Name
		authenticated := false

		switch handlerName {
		case "":
			statusStr = "no handler"
		default:
			handler, err := auth.GetHandler(ctx, handlerName)
			if err != nil {
				statusStr = "handler not loaded"
				break
			}

			status, err := handler.Status(ctx)
			if err != nil {
				statusStr = "check failed"
				break
			}

			authenticated = status.Authenticated
			switch {
			case status.Authenticated:
				statusStr = "authenticated"
			case status.Reason != "":
				statusStr = status.Reason
			default:
				statusStr = "not authenticated"
			}
		}

		result := map[string]any{
			"handler":       fmt.Sprintf("%s (%s)", handlerName, displayName),
			"displayName":   displayName,
			"kind":          "catalog",
			"type":          "catalog",
			"status":        statusStr,
			"authenticated": authenticated,
			"email":         "",
			"username":      "",
			"user":          "",
			"expiresIn":     "",
			"flow":          "",
			"hint":          "",
			"identityType":  "",
			"clientId":      "",
			"tokenFile":     "",
			"name":          "",
			"tenantId":      "",
			"expiresAt":     "",
			"lastRefresh":   "",
			"scopes":        []string{},
			"cachedTokens":  0,
			"profile":       "",
		}

		if !authenticated {
			result["hint"] = fmt.Sprintf("run '%s catalog login %s' to authenticate", cliParams.BinaryName, registryHost)
		}

		results = append(results, result)
	}

	return results
}

// appendRegistryCredentials collects rows for discovered OCI registry
// credentials from Docker/Podman container config files and the native
// credential store (`catalog login` or auth bridge). Container config entries
// are ordered before native store entries for the same host to match runtime
// credential precedence, with each source clearly labeled in the profile column.
func appendRegistryCredentials(binaryName string) []map[string]any {
	dockerEntries, _ := catalog.ListDockerConfigEntries()

	nativeStore := catalog.NewNativeCredentialStoreFor(binaryName, nil)
	nativeEntries, _ := nativeStore.ListCredentialEntries()

	if len(dockerEntries) == 0 && len(nativeEntries) == 0 {
		return nil
	}

	type registryRow struct {
		host       string
		precedence int
		row        map[string]any
	}
	rows := make([]registryRow, 0, len(dockerEntries)+len(nativeEntries))

	for _, entry := range dockerEntries {
		statusStr := "credential stored"
		flowStr := "token"
		authenticated := true
		if entry.Mechanism == catalog.DockerAuthMechanismCredHelper ||
			entry.Mechanism == catalog.DockerAuthMechanismCredsStore {
			statusStr = "credential helper"
			flowStr = ""
			authenticated = false
		}
		rows = append(rows, registryRow{
			host:       entry.Host,
			precedence: 0,
			row:        newRegistryStatusRow(entry.Host, entry.Username, statusStr, flowStr, entry.FormatSource(), authenticated),
		})
	}

	for host, cred := range nativeEntries {
		source := "native store"
		if cred.Handler != "" {
			meta := cred.Handler
			if cred.Profile != "" {
				meta += " / " + cred.Profile
			}
			source = fmt.Sprintf("native store (%s)", meta)
		}
		rows = append(rows, registryRow{
			host:       host,
			precedence: 1,
			row:        newRegistryStatusRow(host, cred.Username, "credential stored", "token", source, true),
		})
	}

	sort.Slice(rows, func(i, j int) bool {
		if rows[i].host != rows[j].host {
			return rows[i].host < rows[j].host
		}
		return rows[i].precedence < rows[j].precedence
	})

	results := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		results = append(results, r.row)
	}

	return results
}

func newRegistryStatusRow(host, username, statusStr, flowStr, source string, authenticated bool) map[string]any {
	return map[string]any{
		"handler":       host,
		"displayName":   host,
		"kind":          "registry",
		"type":          "registry",
		"status":        statusStr,
		"authenticated": authenticated,
		"email":         "",
		"username":      username,
		"user":          username,
		"expiresIn":     "",
		"flow":          flowStr,
		"hint":          "",
		"identityType":  "",
		"clientId":      "",
		"tokenFile":     "",
		"name":          "",
		"tenantId":      "",
		"expiresAt":     "",
		"lastRefresh":   "",
		"scopes":        []string{},
		"cachedTokens":  0,
		"profile":       source,
	}
}

// isValidExpiryTime returns true if the time is a valid expiration/refresh time.
// Returns false for zero time (year 1), Unix epoch zero (1970-01-01), or any
// time before 2000 (clearly invalid for OAuth tokens).
func isValidExpiryTime(t time.Time) bool {
	if t.IsZero() {
		return false
	}
	// Filter out Unix epoch zero (1970-01-01) and any time before 2000.
	// OAuth tokens didn't exist before 2000, so any earlier time is invalid.
	return t.Year() >= 2000
}
