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
// table section: hides the redundant "kind" ("auth") column, caps "flow" and
// non-cluster "profile" widths (preserving the wider cap when cluster-scoped
// rows are present), and marks "user" as Flex so the table fits ~90-100 column
// terminals while expanding cleanly on wider screens.
func authHandlerColumnHints(hasClusterRows bool) map[string]tui.ColumnHint {
	profileMaxWidth := authHandlerProfileMaxWidth
	if hasClusterRows {
		profileMaxWidth = authHandlerClusterProfileMaxWidth
	}
	return map[string]tui.ColumnHint{
		"kind":    {Hidden: true},
		"profile": {DisplayName: "Profile", MaxWidth: profileMaxWidth, Priority: authHandlerProfilePriority},
		"user":    {DisplayName: "User", MaxWidth: authHandlerUserMinWidth, Flex: true, Priority: authHandlerUserPriority},
		"flow":    {DisplayName: "Flow", MaxWidth: authHandlerFlowMaxWidth, Priority: authHandlerFlowPriority},
	}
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
	var outputFlags flags.KvxOutputFlags
	outputFlags.AppName = cliParams.BinaryName
	var exitCodeFlag bool
	var warnWithin time.Duration
	var profile string
	var showAll bool

	cmd := &cobra.Command{
		Use:   "status [handler]",
		Short: "Show authentication status",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Show the current authentication status for auth handlers.

			If no handler is specified, shows status for all registered handlers.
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
		`), settings.CliBinaryName, cliParams.BinaryName),
		SilenceUsage: true,
		Args:         cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}

			// Resolve effective profile: per-command --profile > global --auth-profile > config activeProfile.
			ctx, _, profileExplicit, err := resolveCommandProfile(ctx, cmd, profile)
			if err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			handlers := listActiveHandlers(ctx, cliParams.BinaryName)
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

			if len(results) == 0 {
				err := fmt.Errorf("no auth handlers found")
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			// Collect catalog and registry data (always, for structured output).
			var catalogResults, registryResults []map[string]any
			if len(args) == 0 {
				catalogResults = appendCatalogStatus(ctx, cliParams, nil)
				binName := ""
				if cliParams != nil {
					binName = cliParams.BinaryName
				}
				registryResults = appendRegistryCredentials(binName, nil)
			}

			// In interactive mode, show all sections by default — the TUI lets
			// users filter/explore freely so there is no reason to hide data.
			effectiveShowAll := showAll || outputFlags.Interactive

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
				format == kvx.OutputFormatTree ||
				format == kvx.OutputFormatQuiet ||
				outputFlags.Interactive ||
				outputFlags.Expression != "" ||
				outputFlags.Where != ""
			if useUnified {
				all := make([]map[string]any, 0, len(handlerResults)+len(catalogResults)+len(registryResults))
				all = append(all, handlerResults...)
				if effectiveShowAll {
					all = append(all, catalogResults...)
					all = append(all, registryResults...)
				}
				kvxOpts := []kvx.OutputOption{
					kvx.WithIOStreams(ioStreams),
					kvx.WithOutputContext(ctx),
					kvx.WithOutputNoColor(noColor),
					kvx.WithOutputColumnOrder([]string{"handler", "kind", "status", "flow", "user", "expiresIn", "profile"}),
					kvx.WithOutputColumnarMode(tui.ColumnarModeAlways),
					kvx.WithOutputSchemaJSON(authStatusSchema),
					kvx.WithOutputDisplaySchemaJSON(authStatusDisplaySchema),
				}
				if !outputFlags.Interactive && !kvx.IsStructuredFormat(format) {
					hints := authHandlerColumnHints(hasClusterRows)
					if effectiveShowAll {
						delete(hints, "kind")
					}
					kvxOpts = append(kvxOpts, kvx.WithOutputColumnHints(hints))
				}
				outputOpts := flags.ToKvxOutputOptions(&outputFlags, kvxOpts...)
				if err := outputOpts.Write(all); err != nil {
					return err
				}
			} else {
				// Table/list output: render sections with headers.
				handlerOpts := flags.ToKvxOutputOptions(&outputFlags,
					kvx.WithIOStreams(ioStreams),
					kvx.WithOutputContext(ctx),
					kvx.WithOutputNoColor(noColor),
					kvx.WithOutputColumnOrder([]string{"handler", "profile", "status", "user", "flow", "expiresIn"}),
					kvx.WithOutputColumnarMode(tui.ColumnarModeAlways),
					kvx.WithOutputSchemaJSON(authStatusSchema),
					kvx.WithOutputColumnHints(authHandlerColumnHints(hasClusterRows)),
				)

				if len(handlerResults) > 0 {
					w.SectionHeader("Auth Handlers")
					if err := handlerOpts.Write(handlerResults); err != nil {
						return err
					}
				}

				if effectiveShowAll && len(catalogResults) > 0 {
					w.Plainln("")
					w.SectionHeader("Catalogs")
					catalogOpts := flags.ToKvxOutputOptions(&outputFlags,
						kvx.WithIOStreams(ioStreams),
						kvx.WithOutputContext(ctx),
						kvx.WithOutputNoColor(noColor),
						kvx.WithOutputColumnOrder([]string{"handler", "status"}),
						kvx.WithOutputColumnarMode(tui.ColumnarModeAlways),
						kvx.WithOutputSchemaJSON(authStatusSchema),
					)
					if err := catalogOpts.Write(catalogResults); err != nil {
						return err
					}
				}

				if effectiveShowAll && len(registryResults) > 0 {
					w.Plainln("")
					w.SectionHeader("Registry Credentials")
					registryOpts := flags.ToKvxOutputOptions(&outputFlags,
						kvx.WithIOStreams(ioStreams),
						kvx.WithOutputContext(ctx),
						kvx.WithOutputNoColor(noColor),
						kvx.WithOutputColumnOrder([]string{"handler", "user", "profile"}),
						kvx.WithOutputColumnarMode(tui.ColumnarModeAlways),
						kvx.WithOutputSchemaJSON(authStatusSchema),
					)
					if err := registryOpts.Write(registryResults); err != nil {
						return err
					}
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
			if authenticated, _ := r["authenticated"].(bool); authenticated {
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
		} else {
			row["status"] = "authenticated"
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

// appendRegistryCredentials adds rows for stored OCI registry credentials
// (from `catalog login` or auth bridge). These are shown so users can see all
// credential sources in one place. Registries already represented by a catalog
// row are skipped to avoid duplicates.
func appendRegistryCredentials(binaryName string, results []map[string]any) []map[string]any {
	nativeStore := catalog.NewNativeCredentialStoreFor(binaryName, nil)
	entries, err := nativeStore.ListCredentialEntries()
	if err != nil || len(entries) == 0 {
		return results
	}

	// Build set of hosts already represented by a catalog/handler row.
	// Check both handler names and any registry hosts that might be listed.
	existingHosts := make(map[string]struct{}, len(results))
	for _, r := range results {
		if h, ok := r["handler"].(string); ok {
			existingHosts[h] = struct{}{}
		}
		// Also track registry hosts from the registryHost field if present
		if rh, ok := r["registryHost"].(string); ok && rh != "" {
			existingHosts[rh] = struct{}{}
		}
	}

	// Sort hosts for deterministic output.
	hosts := make([]string, 0, len(entries))
	for host := range entries {
		hosts = append(hosts, host)
	}
	sort.Strings(hosts)

	for _, host := range hosts {
		if _, exists := existingHosts[host]; exists {
			continue
		}
		cred := entries[host]

		// Build source string from handler/profile metadata.
		source := ""
		if cred.Handler != "" {
			source = cred.Handler
			if cred.Profile != "" {
				source += " / " + cred.Profile
			}
		}

		result := map[string]any{
			"handler":       host,
			"displayName":   host,
			"kind":          "registry",
			"type":          "registry",
			"status":        "credential stored",
			"authenticated": true,
			"email":         "",
			"username":      cred.Username,
			"user":          cred.Username,
			"expiresIn":     "",
			"flow":          "token",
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
		results = append(results, result)
	}

	return results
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
