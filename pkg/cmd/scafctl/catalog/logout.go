// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"errors"
	"fmt"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	skvx "github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// LogoutOptions holds options for the catalog logout command.
type LogoutOptions struct {
	Registry  string
	All       bool
	Yes       bool
	CliParams *settings.Run
	IOStreams *terminal.IOStreams
}

// CommandLogout creates the 'catalog logout' command.
func CommandLogout(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	bin := cliBinaryName(cliParams)
	options := &LogoutOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	cmd := &cobra.Command{
		Use:   "logout [registry]",
		Short: "Remove stored credentials for an OCI registry",
		Long: heredoc.Docf(`
			Remove stored credentials for an OCI registry.

			This command removes credentials from the %[1]s native credential
			store. If the credentials were also written to a container auth file
			(Docker/Podman config), those entries are cleaned up as well.

			Use --all to remove all stored registry credentials at once. On an
			interactive terminal --all asks for confirmation unless --yes (-y) is set;
			in non-interactive environments pass --yes (-y).

			Examples:
			  # Remove credentials for a specific registry
			  %[1]s catalog logout ghcr.io

			  # Remove all stored registry credentials
			  %[1]s catalog logout --all --yes
		`, bin),
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				options.Registry = args[0]
			}
			if options.Registry == "" && !options.All {
				w := writer.FromContext(cmd.Context())
				err := fmt.Errorf("specify a registry or use --all to remove all credentials")
				if w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			return runCatalogLogout(cmd.Context(), options)
		},
	}

	cmd.Flags().BoolVar(&options.All, "all", false, "Remove all stored registry credentials")
	cmd.Flags().BoolVarP(&options.Yes, "yes", "y", false, "Skip the confirmation prompt when using --all")

	return cmd
}

func runCatalogLogout(ctx context.Context, opts *LogoutOptions) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	binName := ""
	targetHost := ""
	all := false
	if opts != nil {
		if opts.CliParams != nil {
			binName = opts.CliParams.BinaryName
		}
		targetHost = opts.Registry
		all = opts.All
	}
	nativeStore, err := catalog.ResolveNativeCredentialStoreForLogout(ctx, binName, targetHost, all)
	if err != nil {
		err = fmt.Errorf("failed to initialize credential store: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	if opts.All {
		return logoutAll(ctx, w, nativeStore, opts)
	}

	return logoutRegistry(w, nativeStore, opts.Registry)
}

func logoutAll(ctx context.Context, w *writer.Writer, nativeStore *catalog.NativeCredentialStore, opts *LogoutOptions) error {
	creds, err := nativeStore.ListCredentialEntries()
	if err != nil {
		err = fmt.Errorf("failed to list credentials: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	if len(creds) == 0 {
		w.Info("No stored registry credentials found")
		return nil
	}

	if opts == nil || !opts.Yes {
		var ioStreams *terminal.IOStreams
		var cliParams *settings.Run
		if opts != nil {
			ioStreams = opts.IOStreams
			cliParams = opts.CliParams
		}
		gate := skvx.PromptGateOptions{
			IOStreams: ioStreams,
			CliParams: cliParams,
		}
		noun := "registries"
		if len(creds) == 1 {
			noun = "registry"
		}
		confirmed, confirmErr := skvx.Confirm(
			ctx,
			fmt.Sprintf("Remove stored credentials for all %d %s?", len(creds), noun),
			gate,
			tui.WithPromptDefaultConfirm(false),
		)
		if confirmErr != nil {
			if errors.Is(confirmErr, skvx.ErrCancelled) {
				w.Info("Logout cancelled.")
				return exitcode.WithCode(confirmErr, exitcode.Interrupted)
			}
			if errors.Is(confirmErr, skvx.ErrNonInteractive) {
				err := fmt.Errorf("cannot prompt for confirmation: pass --yes (-y) to confirm")
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}
			err := fmt.Errorf("failed to read confirmation: %w", confirmErr)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		if !confirmed {
			w.Info("Logout cancelled.")
			return nil
		}
	}

	// Clean up container auth entries first
	for host, entry := range creds {
		if entry.ContainerAuthFile != "" {
			if containerErr := nativeStore.DeleteContainerAuth(host); containerErr != nil {
				w.Warningf("Failed to clean container auth for %s: %v", host, containerErr)
			}
		}
	}

	if err := nativeStore.DeleteAll(); err != nil {
		err = fmt.Errorf("failed to delete all credentials: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	w.Infof("Removed credentials for %d registries", len(creds))
	return nil
}

func logoutRegistry(w *writer.Writer, nativeStore *catalog.NativeCredentialStore, registry string) error {
	// Use GetCredential so that registry host normalisation (e.g. stripping
	// https://) is handled consistently, avoiding false "not found" errors when
	// the caller passes a non-canonical form like "https://ghcr.io".
	entry, err := nativeStore.GetCredential(registry)
	if err != nil {
		err = fmt.Errorf("failed to look up credentials for %s: %w", registry, err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	if entry == nil {
		err := fmt.Errorf("no credentials stored for %s", registry)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Clean up container auth if it was written there
	if entry.ContainerAuthFile != "" {
		if containerErr := nativeStore.DeleteContainerAuth(registry); containerErr != nil {
			w.Warningf("Failed to clean container auth for %s: %v", registry, containerErr)
		}
	}

	if err := nativeStore.DeleteCredential(registry); err != nil {
		err = fmt.Errorf("failed to delete credentials for %s: %w", registry, err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	w.Infof("Logout succeeded for %s", registry)
	return nil
}
