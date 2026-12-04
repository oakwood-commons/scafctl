// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package credentialhelper implements the scafctl credential-helper CLI
// commands, exposing scafctl's encrypted credential store via the Docker
// credential helper protocol.
package credentialhelper

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/credentialhelper"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
)

// CommandCredentialHelper returns the credential-helper command group.
//
// This command must remain a direct child of Root() (never nested under auth or
// another subcommand group) because credentialhelper.RewriteAliasArgs rewrites
// docker-credential-<binary> <verb> symlink invocations into top-level
// {"docker-credential-<binary>", "credential-helper", "<verb>"} arguments.
func CommandCredentialHelper(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	cmd := cmdutil.MakeHelpOnlyGroup(&cobra.Command{
		Use:   "credential-helper",
		Short: "Docker/Podman credential helper protocol",
		Long: fmt.Sprintf(`Implements the Docker credential helper protocol, exposing %[1]s's
encrypted credential store (AES-256-GCM) to Docker, Podman, Buildah,
and any OCI client.

Configure Docker to use %[1]s as a credential helper:
  %[1]s credential-helper install --docker

Or add manually to ~/.docker/config.json:
  { "credsStore": "%[1]s" }`, path),
	})

	cmd.AddCommand(commandGet(cliParams))
	cmd.AddCommand(commandStore(cliParams))
	cmd.AddCommand(commandErase(cliParams))
	cmd.AddCommand(commandList(cliParams))
	cmd.AddCommand(commandInstall(ioStreams, path))
	cmd.AddCommand(commandUninstall(ioStreams, path))

	return cmd
}

func resolveHelperBinaryName(ctx context.Context, cliParams *settings.Run) string {
	if ctx != nil {
		if s, ok := settings.FromContext(ctx); ok && s != nil && strings.TrimSpace(s.BinaryName) != "" {
			return s.BinaryName
		}
	}
	if cliParams != nil && strings.TrimSpace(cliParams.BinaryName) != "" {
		return cliParams.BinaryName
	}
	if ctx != nil {
		if app := strings.TrimSpace(paths.AppNameFromContext(ctx)); app != "" {
			return app
		}
	}
	return paths.AppName()
}

func newHelper(ctx context.Context, opts ...credentialhelper.Option) (*credentialhelper.Helper, error) {
	return newHelperWithParams(ctx, nil, opts...)
}

func newHelperWithParams(ctx context.Context, cliParams *settings.Run, opts ...credentialhelper.Option) (*credentialhelper.Helper, error) {
	effectiveBin := resolveHelperBinaryName(ctx, cliParams)
	var cfgRequireSecure bool
	if ctx != nil {
		if cfg := config.FromContext(ctx); cfg != nil {
			cfgRequireSecure = cfg.Settings.RequireSecureKeyring
		}
	}
	requireSecure := secrets.EffectiveRequireSecureKeyring(effectiveBin, cfgRequireSecure)

	store := secrets.UsableContextStore(ctx, effectiveBin)
	if store != nil && !secrets.SatisfiesSecureKeyring(store, requireSecure) {
		if secrets.IsAutoScoped(store) {
			store = nil
		} else {
			backend := store.KeyringBackend()
			if backend == "" {
				backend = "unverified"
			}
			return nil, fmt.Errorf(
				"initialize secrets store: OS keyring is unavailable and settings.requireSecureKeyring is enabled; insecure keyring backend %q cannot be used",
				backend,
			)
		}
	}
	if store == nil {
		var storeOpts []secrets.Option
		if effectiveBin != "" {
			storeOpts = append(storeOpts, secrets.WithBinaryName(effectiveBin))
		}
		storeOpts = append(storeOpts, secrets.WithRequireSecureKeyring(requireSecure))
		var err error
		store, err = secrets.New(storeOpts...)
		if err != nil {
			return nil, fmt.Errorf("initialize secrets store: %w", err)
		}
	}
	// Inject the already-initialised secrets store so the native credential store
	// uses the same backend and binary scope as the credential helper, avoiding a second keyring init.
	nativeStore := catalog.NewNativeCredentialStoreFor(effectiveBin, store)
	allOpts := append([]credentialhelper.Option{credentialhelper.WithNativeStore(nativeStore)}, opts...)
	return credentialhelper.New(store, allOpts...), nil
}

// buildTokenResolver creates a token resolver from the command context
// if an auth registry is available. Returns nil if no registry is present
// (e.g., when PersistentPreRun was not executed).
func buildTokenResolver(ctx context.Context) credentialhelper.TokenResolver {
	registry := auth.RegistryFromContext(ctx)
	if registry == nil {
		return nil
	}
	var resolverOpts []credentialhelper.ResolverOption
	if cfg := config.FromContext(ctx); cfg != nil {
		resolverOpts = append(resolverOpts, credentialhelper.WithCustomHandlers(cfg.Auth.CustomOAuth2))
	}
	return credentialhelper.NewAuthTokenResolver(registry, resolverOpts...)
}

func commandGet(cliParams *settings.Run) *cobra.Command {
	return &cobra.Command{
		Use:   "get",
		Short: "Get credentials for a registry",
		Long:  "Reads a server URL from stdin and writes credentials as JSON to stdout.",
		Args:  cobra.NoArgs,
		// Silence usage on errors - credential helpers should only output JSON
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			input, err := io.ReadAll(io.LimitReader(os.Stdin, credentialhelper.MaxInputSize))
			if err != nil {
				return writeError(os.Stdout, "failed to read input")
			}
			var helperOpts []credentialhelper.Option
			if resolver := buildTokenResolver(cmd.Context()); resolver != nil {
				helperOpts = append(helperOpts, credentialhelper.WithTokenResolver(resolver))
			}
			helper, err := newHelperWithParams(cmd.Context(), cliParams, helperOpts...)
			if err != nil {
				return writeError(os.Stdout, err.Error())
			}
			cred, err := helper.Get(cmd.Context(), string(input))
			if err != nil {
				return writeError(os.Stdout, formatGetError(cmd.Context(), err))
			}
			return json.NewEncoder(os.Stdout).Encode(cred) //nolint:gosec // G117: required by Docker credential helper protocol
		},
	}
}

func commandStore(cliParams *settings.Run) *cobra.Command {
	return &cobra.Command{
		Use:           "store",
		Short:         "Store credentials for a registry",
		Long:          "Reads a JSON credential object from stdin and stores it.",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			input, err := io.ReadAll(io.LimitReader(os.Stdin, credentialhelper.MaxInputSize))
			if err != nil {
				return writeError(os.Stdout, "failed to read input")
			}
			var cred credentialhelper.Credential
			if err := json.Unmarshal(input, &cred); err != nil {
				return writeError(os.Stdout, "invalid JSON input")
			}
			helper, err := newHelperWithParams(cmd.Context(), cliParams)
			if err != nil {
				return writeError(os.Stdout, err.Error())
			}
			if err := helper.Store(cmd.Context(), &cred); err != nil {
				return writeError(os.Stdout, err.Error())
			}
			return nil
		},
	}
}

func commandErase(cliParams *settings.Run) *cobra.Command {
	return &cobra.Command{
		Use:           "erase",
		Short:         "Erase credentials for a registry",
		Long:          "Reads a server URL from stdin and removes credentials for that registry.",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			input, err := io.ReadAll(io.LimitReader(os.Stdin, credentialhelper.MaxInputSize))
			if err != nil {
				return writeError(os.Stdout, "failed to read input")
			}
			helper, err := newHelperWithParams(cmd.Context(), cliParams)
			if err != nil {
				return writeError(os.Stdout, err.Error())
			}
			if err := helper.Erase(cmd.Context(), string(input)); err != nil {
				return writeError(os.Stdout, err.Error())
			}
			return nil
		},
	}
}

func commandList(cliParams *settings.Run) *cobra.Command {
	return &cobra.Command{
		Use:           "list",
		Short:         "List all stored credentials",
		Long:          "Writes a JSON map of server URLs to usernames to stdout.",
		Args:          cobra.NoArgs,
		SilenceUsage:  true,
		SilenceErrors: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			helper, err := newHelperWithParams(cmd.Context(), cliParams)
			if err != nil {
				return writeError(os.Stdout, err.Error())
			}
			result, err := helper.List(cmd.Context())
			if err != nil {
				return writeError(os.Stdout, err.Error())
			}
			return json.NewEncoder(os.Stdout).Encode(result)
		},
	}
}

// writeError writes a Docker credential helper error response to w and returns
// an error to signal non-zero exit. The error message is intentionally NOT
// printed by cobra because SilenceErrors is set.
func writeError(w io.Writer, message string) error {
	resp := credentialhelper.ErrorResponse{Message: message}
	_ = json.NewEncoder(w).Encode(resp)
	return exitcode.WithCode(fmt.Errorf("%s", message), exitcode.GeneralError)
}

// formatGetError renders the message written to the credential-helper error
// response. When the failure is a ReauthRequiredError — a handler was inferred
// but no usable token could be acquired non-interactively — it produces an
// actionable hint naming the exact `auth login` command to run, derived from
// the configured binary name and any subcommand mount prefix.
func formatGetError(ctx context.Context, err error) string {
	var reauth *credentialhelper.ReauthRequiredError
	if errors.As(err, &reauth) {
		inv := settings.InvocationPrefixFromContext(ctx)
		return fmt.Sprintf(
			"no valid credentials for %s: run '%s auth login %s' to re-authenticate "+
				"(interactive login cannot run inside a credential-helper subprocess)",
			reauth.ServerURL, inv, reauth.Handler,
		)
	}
	return err.Error()
}
