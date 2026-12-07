// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	_ "embed"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/hostname"
	"github.com/oakwood-commons/scafctl/pkg/auth/statusrows"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed auth_list_schema.json
var authListDisplaySchema []byte

// authListSchema controls table column display for 'auth token list'. Columns in the
// "required" array resist truncation; "deprecated" fields are hidden in table
// view but still emitted in json/yaml. Property order sets priority tiebreakers.
var authListSchema = []byte(`{
	"type": "array",
	"items": {
		"type": "object",
		"required": ["handler", "tokenKind"],
		"properties": {
			"handler":         { "type": "string", "title": "Handler", "maxLength": 48 },
			"cluster":         { "type": "string", "title": "Cluster", "maxLength": 40 },
			"tokenKind":       { "type": "string", "title": "Kind", "maxLength": 10 },
			"scope":           { "type": "string", "title": "Scope", "maxLength": 40 },
			"expiresIn":       { "type": "string", "title": "Expires", "maxLength": 10 },
			"isExpired":       { "type": "boolean", "title": "Expired" },
			"tokenType":       { "type": "string", "deprecated": true },
			"flow":            { "type": "string", "deprecated": true },
			"sessionId":       { "type": "string", "deprecated": true },
			"expiresAt":       { "type": "string", "deprecated": true },
			"cachedAt":        { "type": "string", "deprecated": true },
			"getTokenCommand": { "type": "string", "deprecated": true }
		}
	}
}`)

// tokenListColumnHints bounds column widths and assigns Flex to scope so
// 'auth token list' renders as a multi-column table on ~100-column terminals
// instead of collapsing into per-row key/value blocks.
var tokenListColumnHints = map[string]tui.ColumnHint{
	"handler":   {MaxWidth: 48, DisplayName: "Handler", Priority: 20, Required: true},
	"tokenKind": {MaxWidth: 10, DisplayName: "Kind", Priority: 15, Required: true},
	"scope":     {MaxWidth: 20, DisplayName: "Scope", Priority: 12, Flex: true},
	"cluster":   {MaxWidth: 24, DisplayName: "Cluster", Priority: 10},
	"expiresIn": {MaxWidth: 10, DisplayName: "Expires", Priority: 8},
	"isExpired": {MaxWidth: 8, DisplayName: "Expired", Priority: 5},
}

// CommandTokenList creates the 'auth token list' command (alias 'ls').
// It shows metadata for all cached tokens (refresh and minted access) for the
// specified handler, or for all handlers when no argument is given.
// Actual token values are never displayed; use 'auth token <handler>' for that.
func CommandTokenList(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	var outputFlags flags.KvxOutputFlags
	var (
		expiredOnly  bool
		validOnly    bool
		purgeExpired bool
		profile      string
		sortBy       string
	)
	binName := resolveBinaryName(cliParams)

	cmd := &cobra.Command{
		Use:   "list [handler]",
		Short: "Show cached refresh and access token metadata",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Show metadata for all cached tokens (refresh and minted access tokens).

			By default all registered auth handlers are queried. When a handler name
			is provided only that handler's cached tokens are shown.

			The output includes token kind (refresh/access), scope, type, expiry,
			cache time, and whether the token is currently expired. Actual token
			values are never displayed here -- use 'scafctl auth token <handler>'
			to retrieve a token value.

			To inspect registered and available authentication handlers rather than
			cached tokens, run 'scafctl get auth-handlers' or 'scafctl auth handlers'.

			Examples:
			  # Show cached tokens for all handlers
			  scafctl auth token list

			  # Show cached tokens for Entra only
			  scafctl auth token list entra

			  # Show only expired tokens
			  scafctl auth token list --expired-only

			  # Show only valid (non-expired) tokens
			  scafctl auth token list --valid-only

			  # Output as JSON
			  scafctl auth token list -o json

			  # Sort by expiry (soonest expiring first)
			  scafctl auth token list --sort expires-at

			  # Remove expired access tokens from the cache (or use 'scafctl auth token purge')
			  scafctl auth token list --purge-expired
		`), settings.CliBinaryName, binName),
		Aliases:           []string{"ls"},
		SilenceUsage:      true,
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: tokenValidArgsFunction,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}
			outputFlags.AppName = binName

			ctx, _, _, err := resolveCommandProfile(ctx, cmd, profile)
			if err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			if expiredOnly && validOnly {
				err := fmt.Errorf("--expired-only and --valid-only are mutually exclusive")
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			if purgeExpired && (expiredOnly || validOnly) {
				err := fmt.Errorf("--purge-expired cannot be combined with --expired-only or --valid-only")
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			if purgeExpired {
				preflightOpts := flags.ToKvxOutputOptions(&outputFlags, kvx.WithIOStreams(ioStreams))
				if flags.ShouldUseKvx(&outputFlags) {
					if err := flags.ValidateMutatingOutputOptions(preflightOpts); err != nil {
						w.Errorf("%v", err)
						return exitcode.WithCode(err, exitcode.InvalidInput)
					}
				}
			}

			handlerNames, emptyDone, err := resolveTokenTargetHandlers(ctx, args, purgeExpired, binName, &outputFlags, ioStreams, cliParams)
			if err != nil || emptyDone {
				return err
			}

			if purgeExpired {
				return runTokenPurge(ctx, handlerNames, binName, &outputFlags, ioStreams, cliParams)
			}

			results := make([]map[string]any, 0)

			outputOpts := flags.ToKvxOutputOptions(&outputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(ctx),
				kvx.WithOutputNoColor(cliParams.NoColor),
				kvx.WithOutputAppName(binName+" auth token list"),
				kvx.WithOutputColumnOrder([]string{"handler", "cluster", "tokenKind", "scope", "expiresIn", "isExpired"}),
				kvx.WithOutputSchemaJSON(authListSchema),
				kvx.WithOutputColumnHints(tokenListColumnHints),
				kvx.WithOutputDisplaySchemaJSON(authListDisplaySchema),
			)

			for _, name := range handlerNames {
				handlerCtx, _ := withHandlerActiveProfile(ctx, name)
				handler, err := getHandler(handlerCtx, name)
				if err != nil {
					w.WarnStderrf("Failed to initialize %s: %v", name, err)
					continue
				}

				lister, ok := handler.(auth.TokenLister)
				if !ok {
					w.WarnStderrf("%s does not support token listing", name)
					continue
				}

				tokens, err := lister.ListCachedTokens(handlerCtx)
				if err != nil {
					w.WarnStderrf("Failed to list tokens for %s: %v", name, err)
					continue
				}

				aliases := statusrows.InstanceAliases(handlerCtx, name)
				for _, t := range tokens {
					results = append(results, cachedTokenInfoToMap(t, binName, aliases))
				}
			}

			if len(results) == 0 {
				if flags.ShouldUseKvx(&outputFlags) {
					return outputOpts.Write(results)
				}
				w.EmptyState("No cached tokens found.", fmt.Sprintf("Run '%s auth login <handler>' to authenticate.", binName))
				if unconfigured := listUnconfiguredOfficialHandlers(ctx); len(unconfigured) > 0 {
					w.PlainStderrf("Additional official auth handlers: %s", strings.Join(unconfigured, ", "))
				}
				return nil
			}

			if expiredOnly || validOnly {
				filtered := make([]map[string]any, 0, len(results))
				for _, r := range results {
					isExpired, _ := r["isExpired"].(bool)
					if expiredOnly && isExpired {
						filtered = append(filtered, r)
					} else if validOnly && !isExpired {
						filtered = append(filtered, r)
					}
				}
				results = filtered
			}

			if len(results) == 0 {
				if flags.ShouldUseKvx(&outputFlags) {
					return outputOpts.Write(results)
				}
				w.EmptyState("No cached tokens matched the filter.", fmt.Sprintf("Run '%s auth token list' to see all cached tokens.", binName))
				return nil
			}

			if sortBy != "" {
				if err := sortTokenResults(results, sortBy); err != nil {
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.InvalidInput)
				}
			}

			return outputOpts.Write(results)
		},
	}

	flags.AddKvxOutputFlagsToStruct(cmd, &outputFlags)
	cmd.Flags().BoolVar(&expiredOnly, "expired-only", false, "Show only expired tokens")
	cmd.Flags().BoolVar(&validOnly, "valid-only", false, "Show only valid (non-expired) tokens")
	cmd.Flags().StringVar(&sortBy, "sort", "", "Sort results by field: handler, kind, scope, expires-at, cached-at")
	cmd.Flags().BoolVar(&purgeExpired, "purge-expired", false, "Remove expired access tokens from the cache (the refresh token and valid tokens are preserved)")
	cmd.Flags().StringVar(&profile, "profile", "", "Named profile for isolated credential storage (e.g. work, personal)")
	return cmd
}

// CommandTokenPurge creates the 'auth token purge' subcommand.
func CommandTokenPurge(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	var outputFlags flags.KvxOutputFlags
	var profile string
	binName := resolveBinaryName(cliParams)

	cmd := &cobra.Command{
		Use:   "purge [handler]",
		Short: "Remove expired access tokens from the cache",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Remove expired access tokens from the cache across all active auth
			handlers, or for a single specified handler. Valid access tokens and
			refresh tokens are preserved.

			Examples:
			  # Purge expired access tokens across all active handlers
			  scafctl auth token purge

			  # Purge expired access tokens for Entra only
			  scafctl auth token purge entra

			  # Purge expired access tokens for a named profile as JSON
			  scafctl auth token purge entra --profile work -o json
		`), settings.CliBinaryName, binName),
		SilenceUsage:      true,
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: tokenValidArgsFunction,
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}
			outputFlags.AppName = binName

			ctx, _, _, err := resolveCommandProfile(ctx, cmd, profile)
			if err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			if flags.ShouldUseKvx(&outputFlags) {
				preflightOpts := flags.ToKvxOutputOptions(&outputFlags, kvx.WithIOStreams(ioStreams))
				if err := flags.ValidateMutatingOutputOptions(preflightOpts); err != nil {
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.InvalidInput)
				}
			}

			handlerNames, emptyDone, err := resolveTokenTargetHandlers(ctx, args, true, binName, &outputFlags, ioStreams, cliParams)
			if err != nil || emptyDone {
				return err
			}

			return runTokenPurge(ctx, handlerNames, binName, &outputFlags, ioStreams, cliParams)
		},
	}

	flags.AddKvxOutputFlagsToStruct(cmd, &outputFlags)
	cmd.Flags().StringVar(&profile, "profile", "", "Named profile for isolated credential storage (e.g. work, personal)")
	return cmd
}

func resolveTokenTargetHandlers(
	ctx context.Context,
	args []string,
	isPurge bool,
	binName string,
	outputFlags *flags.KvxOutputFlags,
	ioStreams *terminal.IOStreams,
	cliParams *settings.Run,
) ([]string, bool, error) {
	w := writer.FromContext(ctx)
	handlerNames := listActiveHandlers(ctx, binName)

	if len(args) > 0 {
		handlerName := args[0]
		if err := validateHandlerName(ctx, handlerName); err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return nil, false, exitcode.WithCode(err, exitcode.InvalidInput)
		}
		return []string{handlerName}, false, nil
	}

	if len(handlerNames) == 0 {
		unconfigured := listUnconfiguredOfficialHandlers(ctx)
		if len(unconfigured) == 0 {
			err := fmt.Errorf("no auth handlers registered")
			if w != nil {
				w.Errorf("%v", err)
			}
			return nil, false, exitcode.WithCode(err, exitcode.GeneralError)
		}
		appSuffix := " auth token list"
		if isPurge {
			appSuffix = " auth token purge"
		}
		opts := flags.ToKvxOutputOptions(outputFlags,
			kvx.WithIOStreams(ioStreams),
			kvx.WithOutputContext(ctx),
			kvx.WithOutputNoColor(cliParams.NoColor),
			kvx.WithOutputAppName(binName+appSuffix),
		)
		if flags.ShouldUseKvx(outputFlags) {
			if isPurge {
				return nil, true, opts.Write(map[string]any{
					"handlers":    []map[string]any{},
					"totalPurged": 0,
				})
			}
			return nil, true, opts.Write([]map[string]any{})
		}
		if w != nil {
			w.Infof("No active authentication sessions.")
			w.Plainln("")
			w.Sublinef("Official auth handlers: %s", strings.Join(unconfigured, ", "))
			w.Sublinef("Run '%s auth login <handler>' to authenticate (downloads automatically on first use).", binName)
		}
		return nil, true, nil
	}

	return handlerNames, false, nil
}

func runTokenPurge(
	ctx context.Context,
	handlerNames []string,
	binName string,
	outputFlags *flags.KvxOutputFlags,
	ioStreams *terminal.IOStreams,
	cliParams *settings.Run,
) error {
	w := writer.FromContext(ctx)
	opts := flags.ToKvxOutputOptions(outputFlags,
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(cliParams.NoColor),
		kvx.WithOutputAppName(binName+" auth token purge"),
	)
	structured := flags.ShouldUseKvx(outputFlags)
	if structured {
		if err := flags.ValidateMutatingOutputOptions(opts); err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	total := 0
	rows := make([]map[string]any, 0, len(handlerNames))
	for _, name := range handlerNames {
		handlerCtx, _ := withHandlerActiveProfile(ctx, name)
		handler, err := getHandler(handlerCtx, name)
		if err != nil {
			if structured {
				rows = append(rows, map[string]any{"handler": name, "purged": 0, "error": err.Error()})
			} else if w != nil {
				w.WarnStderrf("Failed to initialize %s: %v", name, err)
			}
			continue
		}
		purger, ok := handler.(auth.TokenPurger)
		if !ok {
			if structured {
				rows = append(rows, map[string]any{"handler": name, "purged": 0, "status": "skipped: does not support token purging"})
			} else if w != nil {
				w.WarnStderrf("%s does not support token purging", name)
			}
			continue
		}
		n, err := purger.PurgeExpiredTokens(handlerCtx)
		if err != nil {
			if structured {
				rows = append(rows, map[string]any{"handler": name, "purged": 0, "error": err.Error()})
			} else if w != nil {
				w.WarnStderrf("Failed to purge expired tokens for %s: %v", name, err)
			}
			continue
		}
		total += n
		rows = append(rows, map[string]any{"handler": name, "purged": n})
		if !structured && w != nil {
			if n > 0 {
				w.Successf("Purged %d expired access token(s) from %s.", n, name)
			} else {
				w.Infof("No expired access tokens found in %s.", name)
			}
		}
	}

	if structured {
		return opts.Write(map[string]any{
			"handlers":    rows,
			"totalPurged": total,
		})
	}

	if len(handlerNames) > 1 && w != nil {
		if total > 0 {
			w.Successf("Total: purged %d expired access token(s).", total)
		} else {
			w.Infof("No expired access tokens found in any handler.")
		}
	}
	return nil
}

// sortTokenResults sorts the list results in-place by the given field name.
func sortTokenResults(results []map[string]any, field string) error {
	var key string
	switch strings.ToLower(field) {
	case "handler":
		key = "handler"
	case "kind":
		key = "tokenKind"
	case "scope":
		key = "scope"
	case "expires-at", "expiresat":
		key = "expiresAt"
	case "cached-at", "cachedat":
		key = "cachedAt"
	default:
		return fmt.Errorf("unknown sort field %q: valid values are handler, kind, scope, expires-at, cached-at", field)
	}

	sort.Slice(results, func(i, j int) bool {
		vi, vj := results[i][key], results[j][key]
		if ti, ok := vi.(time.Time); ok {
			if tj, ok := vj.(time.Time); ok {
				return ti.Before(tj)
			}
		}
		si, _ := vi.(string)
		sj, _ := vj.(string)
		return si < sj
	})
	return nil
}

// cachedTokenInfoToMap converts a CachedTokenInfo into a map suitable for kvx output.
func cachedTokenInfoToMap(t *auth.CachedTokenInfo, binaryName string, aliases map[string]string) map[string]any {
	row := map[string]any{
		"handler":   t.Handler,
		"tokenKind": t.TokenKind,
		"isExpired": t.IsExpired,
	}

	if t.Hostname != "" {
		if label, ok := hostname.AliasForURL(aliases, t.Hostname); ok {
			row["cluster"] = label
		} else {
			row["cluster"] = hostname.DisplayHostFromURL(t.Hostname)
		}
	}

	if t.Scope != "" {
		row["scope"] = t.Scope
	}
	if t.TokenType != "" {
		row["tokenType"] = t.TokenType
	}
	if t.Flow != "" {
		row["flow"] = string(t.Flow)
	}
	if t.SessionID != "" {
		row["sessionId"] = t.SessionID
	}
	if !t.ExpiresAt.IsZero() {
		row["expiresAt"] = t.ExpiresAt
		if !t.IsExpired {
			row["expiresIn"] = humanDuration(t.TimeUntilExpiry())
		}
	}
	if !t.CachedAt.IsZero() {
		row["cachedAt"] = t.CachedAt
	}

	if t.TokenKind == "access" {
		if t.Scope != "" {
			row["getTokenCommand"] = fmt.Sprintf("%s auth token %s --scope %q --raw", binaryName, t.Handler, t.Scope)
		} else {
			row["getTokenCommand"] = fmt.Sprintf("%s auth token %s --raw", binaryName, t.Handler)
		}
	}

	return row
}

// humanDuration formats a duration in a human-friendly way.
func humanDuration(d time.Duration) string {
	if d <= 0 {
		return "expired"
	}

	hours := int(d.Hours())
	minutes := int(d.Minutes()) % 60
	seconds := int(d.Seconds()) % 60

	switch {
	case hours > 24:
		days := hours / 24
		return fmt.Sprintf("%dd%dh", days, hours%24)
	case hours > 0:
		return fmt.Sprintf("%dh%dm", hours, minutes)
	case minutes > 0:
		return fmt.Sprintf("%dm%ds", minutes, seconds)
	default:
		return fmt.Sprintf("%ds", seconds)
	}
}
