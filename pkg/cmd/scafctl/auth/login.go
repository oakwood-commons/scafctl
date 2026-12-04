// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	hostnameresolver "github.com/oakwood-commons/scafctl/pkg/auth/hostname"
	"github.com/oakwood-commons/scafctl/pkg/auth/loginui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/cmd/scafctl/aliassave"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// CommandLogin creates the 'auth login' command.
func CommandLogin(cliParams *settings.Run, _ *terminal.IOStreams, _ string) *cobra.Command {
	binaryName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binaryName = cliParams.BinaryName
	}

	var (
		tenantID                  string
		clientID                  string
		hostname                  string
		timeout                   time.Duration
		flowStr                   string
		federatedToken            string
		scopes                    []string
		impersonateServiceAccount string
		callbackPort              int
		force                     bool
		skipIfAuthenticated       bool
		registry                  string
		registryScope             string
		writeRegistryAuth         bool
		profile                   string
		browser                   string
		saveAlias                 string
	)

	cmd := &cobra.Command{
		Use:   "login <handler>",
		Short: "Authenticate with an auth handler",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Authenticate with an authentication handler.

			Interactive (browser) logins also work from remote workspaces
			(DevSpaces, Codespaces, and similar) where the browser redirect
			cannot reach this machine: after opening the sign-in URL, scafctl
			offers to paste the full address from the browser's address bar.
			Paste it at the prompt and the login completes from the pasted
			authorization code.

			For the 'entra' handler, this supports multiple authentication flows:
			- interactive: Opens a browser and signs in with authorization code + PKCE
			               (default; automatically falls back to device code when no
			               browser or display is available).
			- device-code: Device code flow via microsoft.com/devicelogin for headless
			               or SSH environments.
			- service-principal: Non-interactive authentication for CI/CD
			- workload-identity: Kubernetes workload identity (AKS)

			For the 'github' handler, this supports:
			- device-code: Device code flow (default). Prints a code and URL; use the
			               TUI "Open URL" action or paste the URL into any browser.
			- interactive: Opens browser and auto-opens the verification page.
			               Without 'clientSecret' configured: device code with browser auto-open
			               (identical to 'gh auth login'). With 'clientSecret': Authorization Code + PKCE.
			
			- pat: Personal access token from environment variables (GITHUB_TOKEN or GH_TOKEN)
			- github-app: GitHub App installation token (for CI/automation)

			For the 'gcp' handler, this supports:
			- interactive: Browser-based OAuth (default for workstations)
			- device-code: Device code flow for headless/SSH environments
			- service-principal: Service account key (GOOGLE_APPLICATION_CREDENTIALS)
			- workload-identity: Workload Identity Federation (GOOGLE_EXTERNAL_ACCOUNT)
			- metadata: GCE metadata server (auto-detected on GCE/GKE/Cloud Run)
			- gcloud-adc: Use existing gcloud Application Default Credentials file

			For Entra service principal flow, set these environment variables:
			- AZURE_CLIENT_ID: Application (client) ID
			- AZURE_TENANT_ID: Directory (tenant) ID
			- AZURE_CLIENT_SECRET: Client secret value

			For Entra workload identity flow, set these environment variables:
			- AZURE_CLIENT_ID: Application (client) ID
			- AZURE_TENANT_ID: Directory (tenant) ID
			- AZURE_FEDERATED_TOKEN_FILE: Path to projected token file
			  OR
			- AZURE_FEDERATED_TOKEN: Raw federated token (for testing)
			  OR
			- --federated-token flag: Pass token directly (for testing)

			By default, the Entra interactive and device code flows use the Azure CLI's public client ID.
			The default GitHub interactive flow uses the built-in OAuth App client ID with
			device code + automatic browser open (no client secret required).
			To use browser redirect (Authorization Code + PKCE), configure 'auth.github.clientSecret'
			in the scafctl config file and use --client-id with your OAuth App's client ID.
			Use --client-id to specify a custom application registration.

			Supported handlers:
			- entra: Microsoft Entra ID
			- github: GitHub
			- gcp: Google Cloud Platform

			Examples:
			  # Login with Entra ID using interactive browser flow (default)
			  scafctl auth login entra

			  # Login with Entra ID using a specific browser
			  scafctl auth login entra --browser msedge

			  # Login with Entra ID using device code flow (headless/SSH)
			  scafctl auth login entra --flow device-code

			  # Login with GitHub (default: device code + browser auto-open, like 'gh auth login')
			  scafctl auth login github

			  # Login with GitHub using browser redirect (requires clientSecret in config)
			  scafctl auth login github --client-id <your-oauth-app-client-id>

			  # Login with GitHub headless device code (SSH/CI: prints code+URL, no browser)
			  scafctl auth login github --flow device-code

			  # Login with GitHub Enterprise Server
			  scafctl auth login github --hostname github.example.com

			  # Login with GitHub PAT (requires GITHUB_TOKEN or GH_TOKEN env var)
			  scafctl auth login github --flow pat

			  # Login with a specific Entra tenant
			  scafctl auth login entra --tenant 08e70e8e-d05c-4449-a2c2-67bd0a9c4e79

			  # Login with a custom client ID
			  scafctl auth login entra --client-id 12345678-abcd-1234-abcd-123456789abc

			  # Login with Entra service principal (requires env vars)
			  scafctl auth login entra --flow service-principal

			  # Login with Entra workload identity (Kubernetes)
			  scafctl auth login entra --flow workload-identity

			  # Login with a custom timeout
			  scafctl auth login entra --timeout 10m

			  # Login with specific scopes
			  scafctl auth login entra --scope https://graph.microsoft.com/User.Read
			  scafctl auth login github --scope repo --scope read:org

			  # Login with GCP using browser OAuth (default)
			  scafctl auth login gcp

			  # Login with GCP device code flow (headless/SSH)
			  scafctl auth login gcp --flow device-code

			  # Login with GCP service account key
			  scafctl auth login gcp --flow service-principal

			  # Login with GCP workload identity federation
			  scafctl auth login gcp --flow workload-identity

			  # Login with GCE metadata server
			  scafctl auth login gcp --flow metadata

			  # Login using existing gcloud ADC credentials
			  scafctl auth login gcp --flow gcloud-adc

			  # Login with GCP service account impersonation
			  scafctl auth login gcp --impersonate-service-account my-sa@project.iam.gserviceaccount.com

			  # Login with GCP and specific scopes
			  scafctl auth login gcp --scope https://www.googleapis.com/auth/bigquery
		`), settings.CliBinaryName, binaryName),
		SilenceUsage: true,
		Args:         flags.RequireArg("handler", binaryName+" auth login gcp"),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			return listKnownHandlers(cmd.Context()), cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}
			handlerName := args[0]

			// Validate the callback port range up front -- it is a static input
			// constraint independent of the handler. Zero means ephemeral.
			if callbackPort != 0 && (callbackPort < auth.MinCallbackPort || callbackPort > auth.MaxCallbackPort) {
				err := fmt.Errorf("--callback-port must be between %d and %d, got %d", auth.MinCallbackPort, auth.MaxCallbackPort, callbackPort)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			// Validate browser flag and loaded configuration up front before handler lookup.
			var effectiveBrowser string
			if cmd.Flags().Changed("browser") {
				if err := auth.ValidateBrowserFlag(browser); err != nil {
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.InvalidInput)
				}
			}
			if loadErr := config.LoadErrorFromContext(ctx); loadErr != nil {
				w.Errorf("%v", loadErr)
				return exitcode.WithCode(loadErr, exitcode.ConfigError)
			}
			if cmd.Flags().Changed("browser") {
				effectiveBrowser = config.NormalizeBrowser(browser)
			} else {
				var err error
				effectiveBrowser, err = auth.ResolveBrowserPreference(ctx, "")
				if err != nil {
					err = fmt.Errorf("invalid auth.browser configuration: %w", err)
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.ConfigError)
				}
			}

			// Resolve effective profile: per-command --profile > global --auth-profile > config activeProfile.
			ctx, effectiveProfile, profileExplicit, err := resolveCommandProfile(ctx, cmd, profile)
			if err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			if !profileExplicit {
				ctx, effectiveProfile = withHandlerActiveProfile(ctx, handlerName)
			}
			if profileExplicit {
				ctx = auth.WithProfileResolved(ctx)
			}

			// Validate handler name against registry
			if err := validateHandlerName(ctx, handlerName); err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			// Get handler to check capabilities
			handler, err := getHandler(ctx, handlerName)
			if err != nil {
				err = fmt.Errorf("failed to initialize auth handler: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			caps := handler.Capabilities()

			// Validate capability-gated flags
			if tenantID != "" && !auth.HasCapability(caps, auth.CapTenantID) {
				err := fmt.Errorf("--tenant is not supported by the %q auth handler", handlerName)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			if hostname != "" && !auth.HasCapability(caps, auth.CapHostname) {
				err := fmt.Errorf("--hostname is not supported by the %q auth handler", handlerName)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			// Resolve a hostname selector (static alias or dynamic inventory)
			// into a concrete endpoint URL before login. Returns the value
			// unchanged when it is already a URL or when the handler has no
			// hostname config, so plain-hostname handlers are unaffected.
			if hostname != "" {
				resolved, rErr := hostnameresolver.Resolve(ctx, handlerName, hostname)
				if rErr != nil {
					w.Errorf("%v", rErr)
					code := exitcode.GeneralError
					if errors.Is(rErr, hostnameresolver.ErrSelectorNotFound) ||
						errors.Is(rErr, hostnameresolver.ErrResolverLoop) ||
						errors.Is(rErr, hostnameresolver.ErrTransformShape) {
						code = exitcode.InvalidInput
					}
					return exitcode.WithCode(rErr, code)
				}
				hostname = resolved
			}
			// --save-alias persists the resolved hostname URL as a static alias,
			// so it needs the hostname capability and a resolved hostname to save.
			// Gate it here (after resolution) rather than deep in the login path.
			if cmd.Flags().Changed("save-alias") {
				switch {
				case !auth.HasCapability(caps, auth.CapHostname):
					err := fmt.Errorf("--save-alias is not supported by the %q auth handler (it does not support hostname aliases)", handlerName)
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.InvalidInput)
				case strings.TrimSpace(saveAlias) == "":
					err := fmt.Errorf("--save-alias requires a non-empty alias name")
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.InvalidInput)
				case hostname == "":
					err := fmt.Errorf("--save-alias requires --hostname (the resolved host is saved under the alias)")
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.InvalidInput)
				}
			}
			if federatedToken != "" && !auth.HasCapability(caps, auth.CapFederatedToken) {
				err := fmt.Errorf("--federated-token is not supported by the %q auth handler", handlerName)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			if len(scopes) > 0 && !auth.HasCapability(caps, auth.CapScopesOnLogin) {
				err := fmt.Errorf("--scope is not supported at login time by the %q auth handler", handlerName)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			if callbackPort != 0 && !auth.HasCapability(caps, auth.CapCallbackPort) {
				err := fmt.Errorf("--callback-port is not supported by the %q auth handler", handlerName)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			// Seed GitHub default login scopes from embedded defaults when neither --scope
			// nor an effective config defaultScopes entry is present. Fresh environments
			// without a materialized config.yaml otherwise omit scopes during login, leaving
			// minted tokens unable to authorize private git clone or git push.
			if handlerName == "github" && !cmd.Flags().Changed("scope") && len(scopes) == 0 {
				cfg := config.FromContext(ctx)
				supportsLoginScopes := len(caps) == 0 || auth.HasCapability(caps, auth.CapScopesOnLogin)
				var hasConfiguredScopes bool
				if cfg != nil && cfg.Auth.GitHub != nil {
					if resolved := auth.ResolveGitHubConfig(cfg.Auth.GitHub, effectiveProfile); resolved != nil && len(resolved.DefaultScopes) > 0 {
						hasConfiguredScopes = true
					}
				}
				if supportsLoginScopes && !hasConfiguredScopes && (cfg == nil || !cfg.Settings.DisableEmbeddedAuthDefaults) {
					if ghDefaults := config.EmbeddedGitHubDefaults(); ghDefaults != nil && len(ghDefaults.DefaultScopes) > 0 {
						scopes = append([]string(nil), ghDefaults.DefaultScopes...)
					}
				}
			}

			// Parse flow
			flow, err := parseFlow(flowStr, handlerName)
			if err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			// Validate impersonation flag
			if impersonateServiceAccount != "" && handlerName != "gcp" {
				err := fmt.Errorf("--impersonate-service-account is only supported by the 'gcp' auth handler")
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			var entraDefaultFlow auth.Flow
			var profileDefaultFlow string
			if handlerName == "entra" {
				entraDefaultFlow = auth.ResolveEntraDefaultFlow(ctx)
				if profileExplicit || auth.GlobalProfileFromContext(ctx) != "" {
					profileDefaultFlow = string(entraDefaultFlow)
				}
			}

			// Apply CLI flag overrides (--client-id, --tenant) and selected
			// --profile/--auth-profile configuration before login. Capabilities()
			// initializes cached plugin wrappers prior to CLI profile selection, so
			// reconfiguration runs even when --flow is explicit (LoginOptions.Flow
			// still takes precedence).
			if clientID != "" || tenantID != "" || profileDefaultFlow != "" {
				if cfgr, ok := handler.(auth.Configurer); ok {
					overrides := make(map[string]string)
					if clientID != "" {
						overrides["clientId"] = clientID
					}
					if tenantID != "" {
						overrides["tenantId"] = tenantID
					}
					if profileDefaultFlow != "" {
						overrides["defaultFlow"] = profileDefaultFlow
					}
					if applyErr := cfgr.ApplyOverrides(ctx, overrides); applyErr != nil {
						err := fmt.Errorf("applying auth handler config overrides: %w", applyErr)
						w.Errorf("%v", err)
						return exitcode.WithCode(err, exitcode.InvalidInput)
					}
				} else if clientID != "" {
					// --client-id requires Configurer support; --tenant is passed via
					// LoginOptions so it works without Configurer.
					err := fmt.Errorf("--client-id is not supported by the %q auth handler", handlerName)
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.InvalidInput)
				}
			}

			// Route to handler-specific login logic
			var loginErr error
			switch handlerName {
			case "entra":
				// If --federated-token is provided, set the env var for workload identity
				if federatedToken != "" {
					if setErr := os.Setenv("AZURE_FEDERATED_TOKEN", federatedToken); setErr != nil { //nolint:gosec // env var name, not credential
						setErr = fmt.Errorf("failed to set federated token: %w", setErr)
						w.Errorf("%v", setErr)
						return exitcode.WithCode(setErr, exitcode.GeneralError)
					}
					// Auto-select workload identity flow if not explicitly set
					if flowStr == "" {
						flow = auth.FlowWorkloadIdentity
					}
				}
				loginErr = loginWithFlowDetection(ctx, w, binaryName, handler, handlerName, flow, tenantID, hostname, callbackPort, effectiveBrowser, timeout, scopes, force, skipIfAuthenticated, entraDefaultFlow)
			default:
				loginErr = loginWithFlowDetection(ctx, w, binaryName, handler, handlerName, flow, tenantID, hostname, callbackPort, effectiveBrowser, timeout, scopes, force, skipIfAuthenticated, auth.Flow(""))
			}

			if loginErr != nil {
				return loginErr
			}

			// Auto-register the profile in config so it's discoverable by
			// auth status, auth switch, and ListConfiguredProfiles.
			if effectiveProfile != "" {
				var configPathOpt string
				if configFlag := cmd.Flag("config"); configFlag != nil && configFlag.Value.String() != "" {
					configPathOpt = configFlag.Value.String()
				}
				mgr := config.NewManager(configPathOpt, config.ManagerOptionsFromContext(ctx)...)
				cfg, loadErr := mgr.Load()
				if loadErr == nil {
					if handlerName != "entra" && handlerName != "github" && handlerName != "gcp" {
						if cfg.Auth.Handlers == nil {
							cfg.Auth.Handlers = make(map[string]config.HandlerConfig)
						}
						if _, exists := cfg.Auth.Handlers[handlerName]; !exists {
							cfg.Auth.Handlers[handlerName] = config.HandlerConfig{}
						}
					}
					auth.EnsureProfileRegistered(cfg, handlerName, effectiveProfile)
					if saveErr := mgr.Save(); saveErr != nil {
						w.Warningf("Profile registered but failed to save config: %v", saveErr)
					}
				}
			}

			// --save-alias: persist the resolved hostname URL as a static alias
			// under auth.handlers.<handler>.hostname.aliases so future logins can
			// reference it by the short name (and `auth token --server <alias>`
			// resolves it). The login already succeeded, so a save failure only
			// warns.
			if saveAlias != "" {
				resolvedURL := hostname
				aliassave.Persist(w, configPathFromCmd(cmd), saveAlias, func(cfg *config.Config) bool {
					hn := ensureHostnameConfig(cfg, handlerName)
					if hn.Aliases == nil {
						hn.Aliases = map[string]string{}
					}
					_, existed := hn.Aliases[saveAlias]
					hn.Aliases[saveAlias] = resolvedURL
					return existed
				}, config.ManagerOptionsFromContext(ctx)...)
			}

			// Post-login registry bridge.
			// Re-create the handler with the same overrides used during login so that
			// token retrieval uses the correct clientID fingerprint and refresh token.
			var discovered []registryWithScope
			if registry == "" {
				// Auto-discover registries from config when --registry is not provided.
				discovered = discoverRegistriesForHandler(ctx, handlerName)
			} else {
				discovered = []registryWithScope{{Host: registry, Scope: registryScope}}
			}

			if len(discovered) == 0 {
				return nil
			}

			binName := ""
			if cliParams != nil {
				binName = cliParams.BinaryName
			}
			var lastBridgeErr error
			for _, reg := range discovered {
				// CLI --registry-scope overrides the config-discovered scope.
				scope := registryScope
				if scope == "" {
					scope = reg.Scope
				}
				if err := bridgeAuthToRegistryPostLoginFor(ctx, binName, w, handler, reg.Host, scope, writeRegistryAuth); err != nil {
					w.Warningf("Failed to bridge credentials to %s: %v", reg.Host, err)
					lastBridgeErr = err
				}
			}
			if lastBridgeErr != nil && len(discovered) == 1 {
				// Only fail when there's a single registry — if multiple were
				// discovered, partial success is acceptable.
				return lastBridgeErr
			}

			return nil
		},
	}

	cmd.Flags().StringVar(&tenantID, "tenant", "", "Azure tenant ID (overrides config, requires tenant_id capability)")
	cmd.Flags().StringVar(&clientID, "client-id", "", "OAuth application/client ID (overrides default)")
	cmd.Flags().StringVar(&hostname, "hostname", "", "Hostname for enterprise/self-hosted instances (requires hostname capability)")
	cmd.Flags().DurationVar(&timeout, "timeout", 5*time.Minute, "Timeout for authentication flow")
	cmd.Flags().StringVar(&flowStr, "flow", "", "Authentication flow (handler-specific)")
	cmd.Flags().StringVar(&federatedToken, "federated-token", "", "Federated token for workload identity (requires federated_token capability)")
	cmd.Flags().StringSliceVar(&scopes, "scope", nil, "OAuth scopes to request during login (requires scopes_on_login capability)")
	cmd.Flags().StringVar(&impersonateServiceAccount, "impersonate-service-account", "", "GCP service account email to impersonate (gcp handler only)")
	cmd.Flags().BoolVar(&force, "force", false, "Re-authenticate even if already logged in (logs out first)")
	cmd.Flags().BoolVar(&skipIfAuthenticated, "skip-if-authenticated", false, "Exit successfully without re-authenticating if already logged in (idempotent for scripts)")
	cmd.Flags().IntVar(&callbackPort, "callback-port", 0, "Fixed port for the OAuth callback server (e.g. 8400); the redirect URI becomes http://localhost:<port>. Register this URI in your app registration. 0 = ephemeral (default).")
	cmd.Flags().StringVar(&registry, "registry", "", "OCI registry to bridge auth credentials to after login (e.g. ghcr.io)")
	cmd.Flags().StringVar(&registryScope, "registry-scope", "", "OAuth scope for registry credential bridging")
	cmd.Flags().BoolVar(&writeRegistryAuth, "write-registry-auth", false, "Also write bridged credentials to container auth file (Docker/Podman interop)")
	cmd.Flags().StringVar(&profile, "profile", "", "Named profile for isolated credential storage (e.g. work, personal)")
	cmd.Flags().StringVar(&browser, "browser", "", "Browser to open for interactive login (e.g., msedge, chrome, firefox, safari; overrides auth.browser and $BROWSER)")
	cmd.Flags().StringVar(&saveAlias, "save-alias", "", "After login, save the resolved --hostname as a static alias under this name (requires hostname capability)")

	return cmd
}

// loginWithFlowDetection handles the login flow for any auth handler using the
// FlowDetector interface for flow auto-detection. Handlers are resolved from
// the registry (as plugins or built-in oauth2). Handler-specific credential
// detection is delegated to the FlowDetector interface on the handler.
func loginWithFlowDetection(ctx context.Context, w *writer.Writer, binaryName string, handler auth.Handler, handlerName string, flow auth.Flow, tenantID, hostname string, callbackPort int, browser string, timeout time.Duration, scopes []string, force, skipIfAuthenticated bool, defaultFlow auth.Flow) error {
	// Use FlowDetector for auto-detection when no flow is explicitly set
	if flow == "" {
		if detector, ok := handler.(auth.FlowDetector); ok {
			available, detectErr := detector.DetectAvailableFlows(ctx)
			if detectErr == nil {
				for _, fa := range available {
					if fa.Available {
						flow = auth.Flow(fa.Flow)
						if fa.Reason != "" {
							w.Verbosef("Flow detection: %s", fa.Reason)
						}
						break
					}
				}
			}
		}
		// Fall back to the provided default flow (or the handler's configured default flow)
		if flow == "" && defaultFlow == "" {
			if dfp, ok := handler.(auth.DefaultFlowProvider); ok {
				defaultFlow = dfp.DefaultFlow()
			}
		}
		if flow == "" && defaultFlow != "" {
			flow = defaultFlow
		}
	}

	// Pre-login check; non-interactive/ambient flows skip the status check unless --skip-if-authenticated is set.
	preLogin, err := auth.PreLoginCheck(ctx, handler, flow, force, skipIfAuthenticated, hostname,
		auth.FlowServicePrincipal, auth.FlowWorkloadIdentity, auth.FlowPAT, auth.FlowClientCredentials, auth.FlowMetadata, auth.FlowGcloudADC)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	switch preLogin.Action {
	case auth.PreLoginProceed:
		// Continue with login
	case auth.PreLoginSkip:
		w.Infof("Already authenticated as %s — skipping login.", preLogin.Identity)
		return nil
	case auth.PreLoginAlreadyAuthenticated:
		w.Warningf("Already authenticated as %s.", preLogin.Identity)
		w.Warningf("Use '%s auth logout %s' to sign out first, or use --force to re-authenticate.", binaryName, handlerName)
		return nil
	}

	return executeLogin(ctx, w, binaryName, handler, flow, tenantID, hostname, callbackPort, browser, timeout, scopes)
}

// executeLogin runs the common login logic for any auth handler. It delegates
// the interactive presentation (kvx status TUI on a terminal, plain text
// otherwise) to loginui.RunLogin, then renders the consolidated success line.
func executeLogin(ctx context.Context, w *writer.Writer, binaryName string, handler auth.Handler, flow auth.Flow, tenantID, hostname string, callbackPort int, browser string, timeout time.Duration, scopes []string) error {
	opts := auth.LoginOptions{
		TenantID:     tenantID,
		Hostname:     hostname,
		Scopes:       scopes,
		Flow:         flow,
		Timeout:      timeout,
		CallbackPort: callbackPort,
		Browser:      browser,
	}

	result, err := loginui.RunLogin(ctx, w, binaryName, handler, opts)
	if err != nil {
		if !errors.Is(err, auth.ErrUserCancelled) {
			w.Errorf("%v", err)
		}
		return err
	}

	w.Plainln("")
	return displayLoginResult(w, result, flow, handler.DisplayName(), auth.ProfileFromContext(ctx))
}

// displayLoginResult prints a consolidated authentication success message.
// Detailed claim and flow information is shown only with --verbose.
func displayLoginResult(w *writer.Writer, result *auth.Result, flow auth.Flow, handlerDisplayName, profile string) error {
	// Build consolidated one-liner: "Logged in to <handler> as <identity> [profile: <p>]"
	identity := result.Claims.DisplayIdentity()
	if identity == "" {
		identity = "unknown user"
	}
	msg := fmt.Sprintf("Logged in to %s as %s", handlerDisplayName, identity)
	if profile != "" {
		msg += fmt.Sprintf(" [profile: %s]", profile)
	}
	w.Success(msg)

	// Verbose: detailed claim and flow info
	if result.Claims.Name != "" {
		w.Verbosef("  Name:     %s", result.Claims.Name)
	}
	if result.Claims.Username != "" && result.Claims.Username != result.Claims.Name {
		w.Verbosef("  Username: %s", result.Claims.Username)
	}
	if result.Claims.Email != "" {
		w.Verbosef("  Email:    %s", result.Claims.Email)
	}
	if result.Claims.TenantID != "" {
		w.Verbosef("  Tenant:   %s", result.Claims.TenantID)
	}

	var flowLabel string
	switch flow {
	case auth.FlowServicePrincipal:
		flowLabel = "Service Principal"
	case auth.FlowWorkloadIdentity:
		flowLabel = "Workload Identity"
	case auth.FlowPAT:
		flowLabel = "Personal Access Token"
	case auth.FlowMetadata:
		flowLabel = "Metadata Server"
	case auth.FlowInteractive:
		flowLabel = "Interactive (Browser OAuth)"
	case auth.FlowDeviceCode:
		flowLabel = "Device Code"
	case auth.FlowGcloudADC:
		flowLabel = "gcloud Application Default Credentials"
	case auth.FlowGitHubApp:
		flowLabel = "GitHub App"
	case auth.FlowClientCredentials:
		flowLabel = "Client Credentials"
	case auth.FlowOnBehalfOf:
		flowLabel = "On-Behalf-Of"
	}
	if flowLabel != "" {
		w.Verbosef("  Flow:     %s", flowLabel)
	}
	return nil
}

// parseFlow converts a flow string to an auth.Flow constant.
// Delegates to auth.ParseFlow in the shared auth package.
func parseFlow(flowStr, handlerName string) (auth.Flow, error) {
	return auth.ParseFlow(flowStr, handlerName)
}

// bridgeAuthToRegistryPostLogin bridges the authenticated handler's token
// to OCI registry credentials and stores them in the native credential store.
func bridgeAuthToRegistryPostLogin(ctx context.Context, w *writer.Writer, handler auth.Handler, registry, scope string, writeRegistryAuth bool) error {
	return bridgeAuthToRegistryPostLoginFor(ctx, "", w, handler, registry, scope, writeRegistryAuth)
}

func bridgeAuthToRegistryPostLoginFor(ctx context.Context, binaryName string, w *writer.Writer, handler auth.Handler, registry, scope string, writeRegistryAuth bool) error {
	username, password, err := catalog.BridgeAuthToRegistry(ctx, handler, registry, scope)
	if err != nil {
		err = fmt.Errorf("failed to bridge %s auth to registry %s: %w", handler.Name(), registry, err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	nativeStore, err := catalog.ResolveNativeCredentialStoreForWrite(ctx, binaryName)
	if err != nil {
		err = fmt.Errorf("failed to initialize registry credential store: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	containerAuthFile := ""
	if writeRegistryAuth {
		if writtenPath, containerErr := nativeStore.WriteContainerAuth(registry, username, password); containerErr != nil {
			w.Warningf("Failed to write container auth file: %v", containerErr)
			w.Warning("Docker/Podman interop may not work.")
		} else {
			containerAuthFile = writtenPath
		}
	}

	// Warn when replacing credentials for a different user.
	if prev := nativeStore.GetPreviousUsername(registry); prev != "" && prev != username {
		w.Warningf("Replacing %s credentials (was: %s, now: %s)", registry, prev, username)
	}

	// Store with handler/profile metadata so auth status can show the source.
	profile := auth.ProfileFromContext(ctx)
	if err := nativeStore.SetCredentialWithSource(registry, username, password, containerAuthFile, handler.Name(), profile); err != nil {
		err = fmt.Errorf("failed to store registry credentials: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	w.Verbosef("Registry credentials stored for %s (via %s handler)", registry, handler.Name())
	return nil
}

// registryWithScope pairs a registry host with an optional OAuth scope
// discovered from the application config.
type registryWithScope struct {
	Host  string
	Scope string
}

// discoverRegistriesForHandler returns OCI registry hosts (with optional
// scopes) that should be automatically bridged after a successful auth login
// for the given handler.
//
// Discovery sources (in order, deduplicated):
//  1. Custom OAuth2 handler config with a Registry field matching handlerName.
//  2. Catalog configs whose AuthProvider matches handlerName.
func discoverRegistriesForHandler(ctx context.Context, handlerName string) []registryWithScope {
	cfg := config.FromContext(ctx)
	if cfg == nil {
		return nil
	}

	seen := make(map[string]struct{})
	var registries []registryWithScope

	add := func(host, scope string) {
		if host == "" {
			return
		}
		if _, ok := seen[host]; ok {
			return
		}
		seen[host] = struct{}{}
		registries = append(registries, registryWithScope{Host: host, Scope: scope})
	}

	// 1. Custom OAuth2 handler's explicit Registry field.
	for _, h := range cfg.Auth.CustomOAuth2 {
		if h.Name == handlerName {
			add(h.Registry, "")
			break
		}
	}

	// 2. Catalogs whose AuthProvider references this handler.
	for _, cat := range cfg.Catalogs {
		if cat.AuthProvider != handlerName {
			continue
		}
		host, _ := catalog.ParseCatalogURL(cat.URL)
		add(host, cat.AuthScope)
	}

	return registries
}
