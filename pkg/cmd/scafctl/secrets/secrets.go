// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package secrets provides commands for managing scafctl secrets.
package secrets

import (
	"context"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/spf13/cobra"
)

// effectiveBinaryName returns the canonical CLI binary name from cliParams,
// falling back to settings.CliBinaryName when unset.
func effectiveBinaryName(cliParams *settings.Run) string {
	if cliParams != nil && strings.TrimSpace(cliParams.BinaryName) != "" {
		return secrets.KeyringServiceFor(cliParams.BinaryName)
	}
	return settings.CliBinaryName
}

// newStoreFromContext returns a usable secrets.Store from ctx when present
// (e.g. via RootOptions.SecretStore), or initializes a store scoped to the
// configured binary name and RequireSecureKeyring setting.
func newStoreFromContext(ctx context.Context, cliParams *settings.Run) (secrets.Store, error) {
	binName := effectiveBinaryName(cliParams)
	if store := secrets.UsableContextStore(ctx, binName); store != nil {
		return store, nil
	}

	cfgFallback := false
	if cfg := config.FromContext(ctx); cfg != nil {
		cfgFallback = cfg.Settings.RequireSecureKeyring
	}
	return secrets.New(
		secrets.WithBinaryName(binName),
		secrets.WithRequireSecureKeyring(secrets.EffectiveRequireSecureKeyring(binName, cfgFallback)),
	)
}

// CommandSecrets creates the 'secrets' command.
func CommandSecrets(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binName := effectiveBinaryName(cliParams)
	envPrefix := settings.SafeEnvPrefix(binName)
	longHelp := strings.ReplaceAll(heredoc.Doc(`
		Securely manage encrypted secrets for authentication and configuration.

		Secrets are encrypted with AES-256-GCM and stored in XDG-compliant locations:
		  - Linux:   ~/.local/share/scafctl/secrets/
		  - macOS:   ~/.local/share/scafctl/secrets/
		  - Windows: %LOCALAPPDATA%\scafctl\secrets\

		The master encryption key is stored in your OS keychain when available
		(macOS Keychain, Windows Credential Manager, or the Linux Secret Service).
		When no OS keychain is available (common on headless, WSL, or CI Linux, or
		headless/isolated macOS sessions without a default user keychain),
		the key falls back to the SCAFCTL_SECRET_KEY environment variable, and then
		to a 0600-permission file under the data directory (master.key). File and
		environment backends are less secure than the OS keychain; set
		settings.requireSecureKeyring in config (or the SCAFCTL_REQUIRE_SECURE_KEYRING
		environment variable) to require the OS keychain and refuse the fallback.

		Internal secrets:
		  Secret names starting with the binary name followed by "." are used internally (e.g. auth tokens).
		  By default they are hidden. Use --all on subcommands to include them.

		Metadata:
		  Optional --description and --tag key=value labels (plus createdAt/updatedAt timestamps)
		  are stored in a 0600-permission plaintext sidecar file (metadata.json) so 'secrets list'
		  can inspect secrets without decrypting values or prompting the OS keychain.
		  Never place secret values in descriptions or tags.
	`), "SCAFCTL_", envPrefix+"_")
	longHelp = strings.ReplaceAll(longHelp, settings.CliBinaryName, binName)

	cmd := cmdutil.MakeHelpOnlyGroup(&cobra.Command{
		Use:          "secrets",
		Aliases:      []string{"secret"},
		Short:        "Manage encrypted secrets",
		Long:         longHelp,
		SilenceUsage: true,
	})

	cmdPath := fmt.Sprintf("%s/%s", path, cmd.Use)
	cmd.AddCommand(CommandList(cliParams, ioStreams, cmdPath))
	cmd.AddCommand(CommandGet(cliParams, ioStreams, cmdPath))
	cmd.AddCommand(CommandSet(cliParams, ioStreams, cmdPath))
	cmd.AddCommand(CommandDelete(cliParams, ioStreams, cmdPath))
	cmd.AddCommand(CommandExists(cliParams, ioStreams, cmdPath))
	cmd.AddCommand(CommandExport(cliParams, ioStreams, cmdPath))
	cmd.AddCommand(CommandImport(cliParams, ioStreams, cmdPath))
	cmd.AddCommand(CommandRotate(cliParams, ioStreams, cmdPath))

	return cmd
}
