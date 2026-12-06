// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package auth

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/atotto/clipboard"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/execcredential"
	hostnameresolver "github.com/oakwood-commons/scafctl/pkg/auth/hostname"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

type tokenGetOptions struct {
	outputFlags  flags.KvxOutputFlags
	scopes       []string
	minValidFor  time.Duration
	forceRefresh bool
	force        bool
	rawToken     bool
	clip         bool
	decode       bool
	curl         bool
	curlURL      string
	exportToken  bool
	execCred     bool
	profile      string
	serverURL    string
}

func registerTokenGetFlags(cmd *cobra.Command, opts *tokenGetOptions, cliParams *settings.Run) {
	binName := resolveBinaryName(cliParams)
	cmd.Flags().StringSliceVar(&opts.scopes, "scope", nil, "OAuth scope(s) for the token (required for handlers with scopes_on_token_request capability)")
	cmd.Flags().DurationVar(&opts.minValidFor, "min-valid-for", auth.DefaultMinValidFor, "Minimum time the token should be valid for")
	cmd.Flags().BoolVar(&opts.forceRefresh, "force-refresh", false, "Force acquiring a new token, ignoring any cached token")
	cmd.Flags().BoolVar(&opts.force, "force", false, "Force acquiring a new token, ignoring any cached token (alias for --force-refresh)")
	cmd.Flags().BoolVar(&opts.rawToken, "raw", false, "Print only the raw access token value (useful for scripting)")
	cmd.Flags().BoolVar(&opts.clip, "clip", false, "Copy the token to the clipboard instead of printing it")
	cmd.Flags().BoolVar(&opts.decode, "decode", false, "Decode and display JWT header and claims from the access token (no signature validation; resolves _claim_names.groups overage when supported); use -o json for full structured output")
	cmd.Flags().BoolVar(&opts.curl, "curl", false, "Emit a ready-to-run curl command with the token injected")
	cmd.Flags().StringVar(&opts.curlURL, "curl-url", "", "URL to embed in the --curl output (default: '<URL>' placeholder)")
	cmd.Flags().BoolVar(&opts.exportToken, "export", false, fmt.Sprintf("Output a shell export statement: eval $(%s auth token ... --export)", binName))
	cmd.Flags().BoolVar(&opts.execCred, "exec-credential", false, "Emit a Kubernetes client-go ExecCredential JSON (for kubectl/oc exec credential plugins; auto-detected when KUBERNETES_EXEC_INFO is set)")
	cmd.Flags().StringVar(&opts.profile, "profile", "", "Named profile for isolated credential storage (e.g. work, personal)")
	cmd.Flags().StringVar(&opts.serverURL, "server", "", "Cluster API server URL selecting which per-cluster token to mint (handlers advertising token_hostname); overrides KUBERNETES_EXEC_INFO")
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.outputFlags)
}

func tokenValidArgsFunction(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	if len(args) > 0 {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	return listKnownHandlers(cmd.Context()), cobra.ShellCompDirectiveNoFileComp
}

// CommandToken creates the 'auth token' command and its subcommands ('get', 'list', 'purge').
func CommandToken(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	opts := &tokenGetOptions{}
	binName := resolveBinaryName(cliParams)

	cmd := &cobra.Command{
		Use:     "token <handler>",
		Aliases: []string{"tokens"},
		Short:   "Get an access token or manage cached tokens",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Get an access token from an auth handler, or inspect and purge cached
			token metadata via subcommands ('list', 'purge', 'get').

			By default ('scafctl auth token <handler>' or 'scafctl auth token get <handler>')
			it prints the raw access token to stdout, which is convenient for scripting
			(command substitution, environment variables, Authorization headers). Use
			-o json|yaml for the full token metadata object, or a render flag
			(--export, --curl, --exec-credential) to shape the token for a specific tool.

			Use 'scafctl auth token list [handler]' to inspect cached refresh and access
			token metadata without revealing token values.
			Use 'scafctl auth token purge [handler]' to remove expired access tokens from
			the cache while preserving valid tokens and refresh tokens.

			For handlers that support per-request scopes (e.g., Entra), the --scope
			flag is required and specifies which resource scope to request.

			For handlers that do NOT support per-request scopes (e.g., GitHub),
			the --scope flag is not accepted. Scopes for these handlers are fixed
			at login time. Use 'scafctl auth login <handler> --scope <scope>' to
			change scopes.

			The token is cached to disk and will be reused if it has sufficient
			remaining validity for the specified --min-valid-for duration.

			WARNING: The token is sensitive and should not be shared or logged.

			Examples:
			  # Get a token for Microsoft Graph (Entra - supports per-request scopes)
			  scafctl auth token entra --scope "https://graph.microsoft.com/.default"

			  # Explicit 'get' subcommand (equivalent)
			  scafctl auth token get github

			  # List cached refresh and access token metadata
			  scafctl auth token list

			  # Purge expired access tokens from the cache
			  scafctl auth token purge

			  # Get a token that will be valid for at least 5 minutes
			  scafctl auth token entra --scope "https://graph.microsoft.com/.default" --min-valid-for 5m

			  # Force a fresh token, bypassing the cache
			  scafctl auth token entra --scope "https://graph.microsoft.com/.default" --force-refresh

			  # Output as JSON (includes full token)
			  scafctl auth token entra --scope "https://management.azure.com/.default" -o json

			  # Decode and display the JWT header and claims from the token (no signature validation)
			  scafctl auth token entra --scope "https://graph.microsoft.com/.default" --decode

			  # Emit a ready-to-run curl command with the token injected
			  scafctl auth token entra --scope "https://management.azure.com/.default" --curl --curl-url "https://management.azure.com/subscriptions?api-version=2020-01-01"

			  # Emit a Kubernetes ExecCredential (for a kubeconfig exec credential plugin)
			  scafctl auth token entra --scope "https://management.azure.com/.default" --exec-credential

			  # Export the token as a shell variable (eval-compatible)
			  eval $(scafctl auth token gcp --scope "https://www.googleapis.com/auth/cloud-platform" --export)
		`), settings.CliBinaryName, binName),
		SilenceUsage:      true,
		Args:              flags.RequireArg("handler", binName+" auth token gcp"),
		ValidArgsFunction: tokenValidArgsFunction,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTokenGet(cmd, args[0], opts, cliParams, ioStreams)
		},
	}

	registerTokenGetFlags(cmd, opts, cliParams)

	cmdPath := fmt.Sprintf("%s/%s", path, "token")
	cmd.AddCommand(commandTokenGet(cliParams, ioStreams))
	cmd.AddCommand(CommandTokenList(cliParams, ioStreams, cmdPath))
	cmd.AddCommand(CommandTokenPurge(cliParams, ioStreams, cmdPath))

	return cmd
}

func commandTokenGet(cliParams *settings.Run, ioStreams *terminal.IOStreams) *cobra.Command {
	opts := &tokenGetOptions{}
	binName := resolveBinaryName(cliParams)

	cmd := &cobra.Command{
		Use:   "get <handler>",
		Short: "Get an access token from an auth handler",
		Long: strings.ReplaceAll(heredoc.Doc(`
			Get an access token from an auth handler.

			This explicit subcommand is equivalent to 'scafctl auth token <handler>'.
			By default it prints the raw access token to stdout.

			Examples:
			  # Get a GitHub token
			  scafctl auth token get github

			  # Get a scoped Entra token as JSON
			  scafctl auth token get entra --scope "https://graph.microsoft.com/.default" -o json
		`), settings.CliBinaryName, binName),
		SilenceUsage:      true,
		Args:              flags.RequireArg("handler", binName+" auth token get gcp"),
		ValidArgsFunction: tokenValidArgsFunction,
		RunE: func(cmd *cobra.Command, args []string) error {
			return runTokenGet(cmd, args[0], opts, cliParams, ioStreams)
		},
	}

	registerTokenGetFlags(cmd, opts, cliParams)
	return cmd
}

func runTokenGet(
	cmd *cobra.Command,
	handlerName string,
	opts *tokenGetOptions,
	cliParams *settings.Run,
	ioStreams *terminal.IOStreams,
) error {
	ctx := cmd.Context()
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}
	binName := resolveBinaryName(cliParams)
	opts.outputFlags.AppName = binName

	if flags.ShouldUseKvx(&opts.outputFlags) {
		preflightOpts := flags.ToKvxOutputOptionsFromCmd(cmd, &opts.outputFlags, kvx.WithIOStreams(ioStreams))
		if err := flags.ValidateMutatingOutputOptions(preflightOpts); err != nil {
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	// Resolve effective profile: per-command --profile > global --auth-profile > config activeProfile.
	ctx, _, profileExplicit, err := resolveCommandProfile(ctx, cmd, opts.profile)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if !profileExplicit {
		ctx, _ = withHandlerActiveProfile(ctx, handlerName)
	}

	forceRefresh := opts.forceRefresh || opts.force

	// Validate handler name against registry
	if err := validateHandlerName(ctx, handlerName); err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	handler, err := getHandler(ctx, handlerName)
	if err != nil {
		err = fmt.Errorf("failed to initialize auth handler: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	caps := handler.Capabilities()

	// Validate --scope against capabilities
	if len(opts.scopes) > 0 && !auth.HasCapability(caps, auth.CapScopesOnTokenRequest) {
		err := fmt.Errorf(
			"the %q auth handler does not support per-request scopes; "+
				"scopes are fixed at login time. Use '%s auth login %s --scope <scope>' to change scopes",
			handlerName, binName, handlerName,
		)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Scope is required for handlers that support per-request scopes,
	// EXCEPT in exec-credential mode.
	execMode := opts.execCred || os.Getenv("KUBERNETES_EXEC_INFO") != ""
	if len(opts.scopes) == 0 && auth.HasCapability(caps, auth.CapScopesOnTokenRequest) && !execMode {
		err := fmt.Errorf("--scope is required for the %q auth handler", handlerName)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Sort scopes for deterministic cache key
	var scope string
	if len(opts.scopes) > 0 {
		sorted := make([]string, len(opts.scopes))
		copy(sorted, opts.scopes)
		sort.Strings(sorted)
		scope = strings.Join(sorted, " ")
	}

	execInfo := os.Getenv(execcredential.ExecInfoEnv)
	var tokenHostname string
	if auth.HasCapability(caps, auth.CapTokenHostname) {
		tokenHostname = opts.serverURL
		if tokenHostname == "" {
			tokenHostname = execcredential.ClusterServerFromExecInfo(execInfo)
		}
	}

	if tokenHostname != "" {
		resolved, rErr := hostnameresolver.Resolve(ctx, handlerName, tokenHostname)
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
		tokenHostname = resolved
	}

	token, err := handler.GetToken(ctx, auth.TokenOptions{
		Scope:        scope,
		MinValidFor:  opts.minValidFor,
		ForceRefresh: forceRefresh,
		Hostname:     tokenHostname,
	})
	if err != nil {
		err = fmt.Errorf("failed to get token: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	wantExecCred := opts.execCred
	if !wantExecCred && execInfo != "" &&
		!opts.rawToken && !opts.clip && !opts.exportToken && !opts.curl && !opts.decode &&
		!flags.ShouldUseKvx(&opts.outputFlags) {
		wantExecCred = true
	}
	emitStdout := func(line string) {
		if !kvx.IsQuietFormat(kvx.OutputFormat(opts.outputFlags.Output)) {
			w.Dataln(line)
		}
	}

	if wantExecCred {
		cred := execcredential.NewWithAPIVersion(
			execcredential.APIVersionFromExecInfo(execInfo),
			token.AccessToken,
			token.ExpiresAt,
		)
		data, marshalErr := cred.JSON()
		if marshalErr != nil {
			marshalErr = fmt.Errorf("failed to encode exec credential: %w", marshalErr)
			w.Errorf("%v", marshalErr)
			return exitcode.WithCode(marshalErr, exitcode.GeneralError)
		}
		emitStdout(string(data))
		return nil
	}

	if opts.rawToken {
		emitStdout(token.AccessToken)
		return nil
	}

	if opts.clip {
		if err := clipboard.WriteAll(token.AccessToken); err != nil {
			err = fmt.Errorf("failed to copy token to clipboard: %w", err)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		w.Successf("Token copied to clipboard (expires in %s).", humanDuration(token.TimeUntilExpiry()))
		return nil
	}

	if opts.exportToken {
		varName := tokenExportVarName(handlerName)
		emitStdout(fmt.Sprintf("export %s=%s", varName, token.AccessToken))
		return nil
	}

	if opts.curl {
		url := opts.curlURL
		if url == "" {
			url = "<URL>"
		}
		emitStdout(fmt.Sprintf("curl -H %q %q",
			fmt.Sprintf("Authorization: %s %s", token.TokenType, token.AccessToken), url))
		return nil
	}

	if opts.decode {
		decoded, decErr := decodeJWT(token.AccessToken)
		if decErr != nil {
			decErr = fmt.Errorf("failed to decode JWT: %w", decErr)
			w.Errorf("%v", decErr)
			return exitcode.WithCode(decErr, exitcode.GeneralError)
		}

		if hasGroupsOverage(decoded) {
			payload, ok := decoded["payload"].(map[string]any)
			if !ok {
				payload = map[string]any{}
				decoded["payload"] = payload
			}
			payload["groups_overage"] = true
			if gp, ok := handler.(auth.GroupsProvider); ok {
				w.WarnStderrf("Groups overage detected: fetching full group membership...")
				groups, grpErr := gp.GetGroups(ctx)
				if grpErr != nil {
					if auth.IsGroupsNotSupported(grpErr) {
						payload["groups_resolved_error"] = auth.ErrGroupsNotSupported.Error()
					} else {
						payload["groups_resolved_error"] = grpErr.Error()
					}
				} else {
					if groups == nil {
						groups = []string{}
					}
					payload["groups_resolved"] = groups
					payload["groups_resolved_count"] = len(groups)
				}
			} else {
				payload["groups_resolved_error"] = auth.ErrGroupsNotSupported.Error()
			}
		}

		noColor := cliParams != nil && cliParams.NoColor
		outputOpts := buildTokenOutputOptions(ctx, cmd, &opts.outputFlags, ioStreams, noColor, binName+" auth token --decode")
		return outputOpts.Write(decoded)
	}

	// Default output is the raw token for scriptability. The structured
	// metadata object is opt-in via -o / --interactive / --expression / --where.
	if !flags.ShouldUseKvx(&opts.outputFlags) {
		w.Plainln(token.AccessToken)
		return nil
	}

	result := map[string]any{
		"handler":     handlerName,
		"flow":        string(token.Flow),
		"scope":       token.Scope,
		"tokenType":   token.TokenType,
		"expiresAt":   token.ExpiresAt,
		"expiresIn":   token.TimeUntilExpiry().String(),
		"accessToken": token.AccessToken,
	}

	if token.SessionID != "" {
		result["sessionId"] = token.SessionID
	}

	noColor := cliParams != nil && cliParams.NoColor
	outputOpts := buildTokenOutputOptions(ctx, cmd, &opts.outputFlags, ioStreams, noColor, binName+" auth token")

	return outputOpts.Write(result)
}

func buildTokenOutputOptions(
	ctx context.Context,
	cmd *cobra.Command,
	outputFlags *flags.KvxOutputFlags,
	ioStreams *terminal.IOStreams,
	noColor bool,
	appName string,
) *kvx.OutputOptions {
	return flags.ToKvxOutputOptionsFromCmd(
		cmd,
		outputFlags,
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputAutoDecode(kvx.AutoDecodeLazy),
	)
}

// hasGroupsOverage reports whether the decoded JWT payload contains a groups
// overage indicator.
func hasGroupsOverage(decoded map[string]any) bool {
	payload, ok := decoded["payload"].(map[string]any)
	if !ok {
		return false
	}
	claimNames, ok := payload["_claim_names"].(map[string]any)
	if !ok {
		return false
	}
	_, hasGroups := claimNames["groups"]
	return hasGroups
}

// decodeJWT parses a JWT and returns a map with "header" and "payload" keys,
// each containing the decoded claims for that section.
// The token signature is NOT validated — this is for display/debugging only.
func decodeJWT(tokenStr string) (map[string]any, error) {
	parts := strings.Split(tokenStr, ".")
	if len(parts) < 2 {
		return nil, fmt.Errorf("not a valid JWT: expected at least 2 dot-separated segments, got %d", len(parts))
	}

	decodedHeader, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, fmt.Errorf("failed to base64-decode JWT header: %w", err)
	}
	decodedPayload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, fmt.Errorf("failed to base64-decode JWT payload: %w", err)
	}

	var header map[string]any
	if err := json.Unmarshal(decodedHeader, &header); err != nil {
		return nil, fmt.Errorf("failed to parse JWT header JSON: %w", err)
	}

	var payload map[string]any
	if err := json.Unmarshal(decodedPayload, &payload); err != nil {
		return nil, fmt.Errorf("failed to parse JWT payload JSON: %w", err)
	}

	for _, field := range []string{"exp", "iat", "nbf", "auth_time"} {
		if v, ok := payload[field]; ok {
			if ts, ok := jwtFloat64(v); ok {
				payload[field+"_human"] = time.Unix(int64(ts), 0).UTC().Format(time.RFC3339)
			}
		}
	}

	return map[string]any{
		"header":  header,
		"payload": payload,
	}, nil
}

func jwtFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

func tokenExportVarName(handlerName string) string {
	return strings.ToUpper(handlerName) + "_TOKEN"
}
