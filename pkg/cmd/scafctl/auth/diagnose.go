// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	_ "embed"
	"fmt"
	"strings"
	"time"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	authpkg "github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/diagnose"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerinfo"
	authofficial "github.com/oakwood-commons/scafctl/pkg/auth/official"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// pluginStartupWarnThreshold is the latency above which a plugin handler
// startup is flagged as slow during 'auth diagnose'.
const pluginStartupWarnThreshold = 2 * time.Second

//go:embed auth_diagnose_schema.json
var authDiagnoseDisplaySchema []byte

// clockSkewCheckFunc is the function used to perform the clock skew check.
// Tests can replace this to avoid real network calls.
var clockSkewCheckFunc = func(ctx context.Context) diagnose.Check {
	return diagnose.RunClockSkewCheck(ctx, nil)
}

// CommandDiagnose creates the 'auth diagnose' command.
func CommandDiagnose(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	var outputFlags flags.KvxOutputFlags
	var liveToken bool

	cmd := &cobra.Command{
		Use:     "diagnose",
		Aliases: []string{"doctor"},
		Short:   "Run auth diagnostics and report any issues",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Run a series of diagnostic checks on the authentication configuration
			and report any issues found.

			Checks include:
			  - Auth registry health (handlers registered)
			  - Config file presence and auth sections
			  - Environment variables for each handler
			  - Secrets store health (master-key acquisition — auth depends on it)
			  - Clock skew (compares local time against an HTTPS server)
			  - Current authentication status (are you logged in?)
			  - Cached token health (expired tokens, missing tokens)

			When a handler name is provided, the handler status and cache checks
			are scoped to that handler only.

			Use --live-token to also attempt a live token fetch for each authenticated
			handler, confirming end-to-end token acquisition works.

			Examples:
			  # Run auth diagnostics (all handlers)
			  scafctl auth diagnose

			  # Run diagnostics for Entra only
			  scafctl auth diagnose entra

			  # Run diagnostics and attempt a live token fetch
			  scafctl auth diagnose --live-token

			  # Output diagnostics as JSON
			  scafctl auth diagnose -o json
		`), settings.CliBinaryName, cliParams.BinaryName),
		SilenceUsage: true,
		Args:         cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}
			outputFlags.AppName = cliParams.BinaryName
			outputFlags.FormatExplicit = cmd.Flags().Changed("output")

			var checks []diagnose.Check
			addCheck := func(c diagnose.Check) {
				checks = append(checks, c)
			}

			// ── 1. Auth registry ──────────────────────────────────────────────
			handlerNames := listActiveHandlers(ctx, cliParams.BinaryName)
			if len(handlerNames) == 0 {
				unconfigured := listUnconfiguredOfficialHandlers(ctx)
				if len(unconfigured) > 0 {
					addCheck(diagnose.Check{
						Category: "registry",
						Name:     "auth registry",
						Status:   diagnose.StatusInfo,
						Message:  fmt.Sprintf("no handlers installed yet — available: %v", unconfigured),
					})
				} else {
					addCheck(diagnose.Check{
						Category: "registry",
						Name:     "auth registry",
						Status:   diagnose.StatusFail,
						Message:  "no auth handlers registered — registry may not be initialised",
					})
				}
			} else {
				addCheck(diagnose.Check{
					Category: "registry",
					Name:     "auth registry",
					Status:   diagnose.StatusOK,
					Message:  fmt.Sprintf("registered handlers: %v", handlerNames),
				})
			}

			// ── 1.5. Handler source ──────────────────────────────────────────
			officialReg := authofficial.RegistryFromContext(ctx)
			authReg := authpkg.RegistryFromContext(ctx)
			checkedSources := make(map[string]struct{})
			if officialReg != nil {
				for _, name := range officialReg.Names() {
					checkedSources[name] = struct{}{}
					source := handlerSource(ctx, authReg, name)
					status := diagnose.StatusOK
					if source == "not found" {
						status = diagnose.StatusWarn
					}
					addCheck(diagnose.Check{
						Category: "source",
						Name:     fmt.Sprintf("%s: handler source", name),
						Status:   status,
						Message:  fmt.Sprintf("Handler source: %s", source),
					})
				}
			}
			for _, name := range handlerNames {
				if _, already := checkedSources[name]; already {
					continue
				}
				source := handlerSource(ctx, authReg, name)
				if source == "not found" {
					continue
				}
				addCheck(diagnose.Check{
					Category: "source",
					Name:     fmt.Sprintf("%s: handler source", name),
					Status:   diagnose.StatusOK,
					Message:  fmt.Sprintf("Handler source: %s", source),
				})
			}

			// ── 1.6. Plugin startup latency ──────────────────────────────────
			if authReg != nil {
				for _, name := range handlerNames {
					h, hErr := authReg.Get(name)
					if hErr != nil {
						continue
					}
					if pw, ok := h.(*plugin.AuthHandlerWrapper); ok {
						latency := pw.StartupLatency()
						status := diagnose.StatusOK
						msg := fmt.Sprintf("Handler startup: %s (plugin)", latency.Round(time.Millisecond))
						if latency > pluginStartupWarnThreshold {
							status = diagnose.StatusWarn
							msg += " -- slow startup"
						}
						addCheck(diagnose.Check{
							Category: "startup",
							Name:     fmt.Sprintf("%s: startup latency", name),
							Status:   status,
							Message:  msg,
						})
					} else {
						addCheck(diagnose.Check{
							Category: "startup",
							Name:     fmt.Sprintf("%s: startup latency", name),
							Status:   diagnose.StatusOK,
							Message:  fmt.Sprintf("Handler startup: n/a (%s, not measured)", handlerinfo.ClassifyHandlerSource(h)),
						})
					}
				}
			}

			// ── 2. Config file ────────────────────────────────────────────────
			cfgPath, cfgPathErr := paths.SearchConfigFileFor(cliParams.BinaryName)
			if cfgPathErr != nil {
				addCheck(diagnose.Check{
					Category: "config",
					Name:     "config file",
					Status:   diagnose.StatusWarn,
					Message:  "config file not found — using built-in defaults",
				})
			} else {
				addCheck(diagnose.Check{
					Category: "config",
					Name:     "config file",
					Status:   diagnose.StatusOK,
					Message:  cfgPath,
				})
			}

			// Auth sections in config
			cfg := config.FromContext(ctx)
			if cfg != nil {
				if cfg.Auth.Entra != nil {
					addCheck(diagnose.Check{
						Category: "config",
						Name:     "config entra section",
						Status:   diagnose.StatusOK,
						Message:  fmt.Sprintf("clientId=%q tenantId=%q", cfg.Auth.Entra.ClientID, cfg.Auth.Entra.TenantID),
					})
				}
				if cfg.Auth.GitHub != nil {
					addCheck(diagnose.Check{
						Category: "config",
						Name:     "config github section",
						Status:   diagnose.StatusOK,
						Message:  fmt.Sprintf("clientId=%q hostname=%q", cfg.Auth.GitHub.ClientID, cfg.Auth.GitHub.Hostname),
					})
				}
				if cfg.Auth.GCP != nil {
					addCheck(diagnose.Check{
						Category: "config",
						Name:     "config gcp section",
						Status:   diagnose.StatusOK,
						Message:  fmt.Sprintf("clientId=%q impersonate=%q", cfg.Auth.GCP.ClientID, cfg.Auth.GCP.ImpersonateServiceAccount),
					})
				}
			}

			// ── 3. Environment variables ──────────────────────────────────────
			for _, c := range diagnose.RunEnvVarChecks() {
				addCheck(c)
			}

			// ── 3.4. Secrets store (master-key acquisition) ───────────────────
			// Auth persists tokens by encrypting them with the master key held
			// in the secrets store's keyring. If the store cannot init, every
			// login and token-cache operation fails. The probe is read-only: it
			// never generates or persists a key.
			requireSecureKeyring := secrets.EffectiveRequireSecureKeyring(cliParams.BinaryName, cfg != nil && cfg.Settings.RequireSecureKeyring)
			addCheck(diagnose.RunSecretsStoreCheckFor(cliParams.BinaryName, requireSecureKeyring))

			// ── 3.5. Clock skew ───────────────────────────────────────────────
			addCheck(clockSkewCheckFunc(ctx))

			// ── 4. Handler authentication status & token health ───────────────
			// When a handler name is provided, scope checks to that handler only.
			if len(args) > 0 {
				handlerName := args[0]
				if err := validateHandlerName(ctx, handlerName); err != nil {
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.InvalidInput)
				}
				handlerNames = []string{handlerName}
			}

			for _, name := range handlerNames {
				handler, err := getHandler(ctx, name)
				if err != nil {
					addCheck(diagnose.Check{
						Category: "handler",
						Name:     fmt.Sprintf("%s: init", name),
						Status:   diagnose.StatusFail,
						Message:  err.Error(),
					})
					continue
				}

				status, err := handler.Status(ctx)
				if err != nil {
					addCheck(diagnose.Check{
						Category: "handler",
						Name:     fmt.Sprintf("%s: status", name),
						Status:   diagnose.StatusFail,
						Message:  err.Error(),
					})
					continue
				}

				if !status.Authenticated {
					addCheck(diagnose.Check{
						Category: "handler",
						Name:     fmt.Sprintf("%s: authenticated", name),
						Status:   diagnose.StatusWarn,
						Message:  fmt.Sprintf("not authenticated — run '%s auth login %s'", cliParams.BinaryName, name),
					})
					continue
				}

				identity := ""
				if status.Claims != nil {
					identity = status.Claims.DisplayIdentity()
				}
				msg := fmt.Sprintf("authenticated as %q", identity)
				if !status.ExpiresAt.IsZero() {
					msg += fmt.Sprintf(", expires in %s", humanDuration(time.Until(status.ExpiresAt)))
				}
				addCheck(diagnose.Check{
					Category: "handler",
					Name:     fmt.Sprintf("%s: authenticated", name),
					Status:   diagnose.StatusOK,
					Message:  msg,
				})

				// Cached token summary
				if lister, ok := handler.(authpkg.TokenLister); ok {
					tokens, err := lister.ListCachedTokens(ctx)
					if err != nil {
						addCheck(diagnose.Check{
							Category: "cache",
							Name:     fmt.Sprintf("%s: token cache", name),
							Status:   diagnose.StatusWarn,
							Message:  fmt.Sprintf("could not read cached tokens: %v", err),
						})
					} else {
						expired := 0
						for _, t := range tokens {
							if t.IsExpired {
								expired++
							}
						}
						cacheMsg := fmt.Sprintf("%d cached token(s)", len(tokens))
						cacheStatus := diagnose.StatusOK
						if expired > 0 {
							cacheMsg += fmt.Sprintf(", %d expired", expired)
							cacheStatus = diagnose.StatusWarn
						}
						addCheck(diagnose.Check{
							Category: "cache",
							Name:     fmt.Sprintf("%s: token cache", name),
							Status:   cacheStatus,
							Message:  cacheMsg,
						})
					}
				}

				// Live token fetch
				if liveToken && authpkg.HasCapability(handler.Capabilities(), authpkg.CapScopesOnTokenRequest) {
					// Cannot do a generic live fetch without a scope — report info
					addCheck(diagnose.Check{
						Category: "live",
						Name:     fmt.Sprintf("%s: live token", name),
						Status:   diagnose.StatusInfo,
						Message:  "handler requires --scope for token fetch; use '" + cliParams.BinaryName + " auth token " + name + " --scope <scope>' to test manually",
					})
				} else if liveToken {
					_, err := handler.GetToken(ctx, authpkg.TokenOptions{
						MinValidFor: authpkg.DefaultMinValidFor,
					})
					if err != nil {
						addCheck(diagnose.Check{
							Category: "live",
							Name:     fmt.Sprintf("%s: live token", name),
							Status:   diagnose.StatusFail,
							Message:  err.Error(),
						})
					} else {
						addCheck(diagnose.Check{
							Category: "live",
							Name:     fmt.Sprintf("%s: live token", name),
							Status:   diagnose.StatusOK,
							Message:  "token acquired successfully",
						})
					}
				}
			}

			// ── 5. Summary ────────────────────────────────────────────────────
			failCount := 0
			var failedNames []string
			for _, c := range checks {
				if c.Status == diagnose.StatusFail {
					failCount++
					failedNames = append(failedNames, c.Name)
				}
			}

			results := make([]map[string]any, 0, len(checks))
			for _, c := range checks {
				results = append(results, map[string]any{
					"category": c.Category,
					"check":    c.Name,
					"status":   string(c.Status),
					"message":  c.Message,
				})
			}
			// Omit "category" from ColumnOrder so kvx auto-hides the grouped column
			// when rendering grouped tables via x-kvx-groupBy: "category".
			outputOpts := flags.ToKvxOutputOptions(&outputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(ctx),
				kvx.WithOutputNoColor(cliParams.NoColor),
				kvx.WithOutputAppName(cliParams.BinaryName+" auth diagnose"),
				kvx.WithOutputDisplaySchemaJSON(authDiagnoseDisplaySchema),
				kvx.WithOutputSchemaJSON(authDiagnoseDisplaySchema),
				kvx.WithOutputColumnOrder([]string{"status", "check", "message"}),
				kvx.WithOutputColumnHints(authDiagnoseColumnHints()),
				kvx.WithOutputArrayStyle(tui.ArrayStyleNone),
			)
			displayResults := results
			if outputOpts.Where != "" {
				filtered, filterErr := kvx.FilterSliceWhere(outputOpts.Where, results, nil)
				if filterErr != nil {
					return exitcode.WithCode(filterErr, exitcode.InvalidInput)
				}
				displayResults = filtered
				outputOpts.Where = ""
			}
			outputOpts.SummaryFooter = formatAuthDiagnoseSummary(displayResults)
			isQuiet := (cliParams != nil && cliParams.IsQuiet) || (w != nil && w.IsQuiet())
			if !isQuiet || kvx.IsStructuredFormat(outputOpts.Format) || outputOpts.Expression != "" {
				if err := outputOpts.Write(displayResults); err != nil {
					return err
				}
			}

			// Signal failure via a non-zero exit code in every output mode, so
			// automated preflight (e.g. `auth diagnose -o json`) does not get a
			// false all-clear when a check reports StatusFail.
			if failCount > 0 {
				err := fmt.Errorf("one or more diagnostic checks failed: %s", strings.Join(failedNames, ", "))
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}
			return nil
		},
	}

	flags.AddKvxOutputFlagsToStruct(cmd, &outputFlags)
	cmd.Flags().BoolVar(&liveToken, "live-token", false, "Attempt a live token fetch for each authenticated handler to confirm end-to-end health")

	return cmd
}

func formatAuthDiagnoseSummary(rows []map[string]any) string {
	var failCount, warnCount, okCount int
	for _, r := range rows {
		switch fmt.Sprint(r["status"]) {
		case string(diagnose.StatusFail):
			failCount++
		case string(diagnose.StatusWarn):
			warnCount++
		case string(diagnose.StatusOK):
			okCount++
		case string(diagnose.StatusInfo):
			// info checks do not affect counts
		}
	}
	switch {
	case failCount > 0:
		return fmt.Sprintf("Diagnostics complete: %d failure(s), %d warning(s), %d ok", failCount, warnCount, okCount)
	case warnCount > 0:
		return fmt.Sprintf("Diagnostics complete: %d warning(s), %d ok (no failures)", warnCount, okCount)
	default:
		return fmt.Sprintf("Diagnostics complete: all %d checks passed.", okCount)
	}
}

func authDiagnoseColumnHints() map[string]tui.ColumnHint {
	return map[string]tui.ColumnHint{
		"status":   {DisplayName: "Status", MaxWidth: 10, Priority: 18, Required: true, Format: "status"},
		"category": {DisplayName: "Category", MaxWidth: 12, Priority: 12},
		"check":    {DisplayName: "Check", MaxWidth: 48, Priority: 20, Required: true},
		"message":  {DisplayName: "Message", MaxWidth: 30, Priority: 8, Flex: true},
	}
}

// handlerSource classifies a handler's origin based on its registry presence:
//   - "built-in" if the handler is registered natively
//   - "custom-oauth2" if the handler was registered from auth.customOAuth2
//   - "plugin" if the handler is a plugin wrapper
//   - "not found" if the handler is not registered
func handlerSource(ctx context.Context, authReg *authpkg.Registry, name string) string {
	if authReg == nil || !authReg.HasContext(ctx, name) {
		return "not found"
	}
	handler, ok := authReg.GetRegistered(name)
	if !ok || handler == nil {
		return "not found"
	}
	return handlerinfo.ClassifyHandlerSource(handler)
}
