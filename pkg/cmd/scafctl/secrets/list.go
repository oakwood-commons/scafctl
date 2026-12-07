// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package secrets

import (
	_ "embed"
	"fmt"

	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/secrets"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed secrets_list_schema.json
var secretsListSchemaJSON []byte

// secretsListColumnHints configures table column widths and priority for secrets list.
var secretsListColumnHints = map[string]tui.ColumnHint{
	"name":        {DisplayName: "Name", MaxWidth: 48, Priority: 20, Required: true},
	"type":        {DisplayName: "Type", MaxWidth: 10, Priority: 12},
	"description": {DisplayName: "Description", MaxWidth: 30, Priority: 10, Flex: true},
	"updatedAt":   {DisplayName: "Updated", MaxWidth: 20, Priority: 6},
	"tags":        {Hidden: true},
	"createdAt":   {Hidden: true},
}

// listOptions holds the options for the list command.
type listOptions struct {
	flags.KvxOutputFlags
	All bool
}

// CommandList creates the 'secrets list' command.
func CommandList(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	binName := effectiveBinaryName(cliParams)
	opts := &listOptions{
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binName},
	}

	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List secrets",
		Long: fmt.Sprintf(
			"List stored secrets and their plaintext metadata without decrypting values or accessing the OS keychain.\n"+
				"By default, internal %s.* secrets are excluded. Use --all to include them.\n"+
				"Use -w/--where CEL expressions to filter results (for example: -w 'has(_.tags) && _.tags[\"env\"] == \"prod\"').",
			binName,
		),
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			w := writer.FromContext(ctx)
			if w == nil {
				return fmt.Errorf("writer not initialized in context")
			}

			if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			activeBin := effectiveBinaryName(cliParams)
			var err error
			var (
				names   []string
				metaMap map[string]secrets.SecretMetadata
			)
			if store := secrets.UsableContextStore(ctx, activeBin); store != nil {
				names, err = store.List(ctx)
				if err == nil {
					if ms, ok := store.(secrets.MetadataStore); ok {
						metaMap, err = ms.ListMetadata(ctx)
					}
				}
			} else {
				names, err = secrets.ListNamesReadOnly(ctx, secrets.WithBinaryName(activeBin))
				if err == nil {
					metaMap, err = secrets.ListMetadataReadOnly(ctx, secrets.WithBinaryName(activeBin))
				}
			}
			if err != nil {
				err := fmt.Errorf("failed to list secrets: %w", err)
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}

			items := secrets.ListSecretItemsWithMetadata(names, metaMap, opts.All, activeBin)

			kvxOpts := flags.ToKvxOutputOptionsFromCmd(cmd, &opts.KvxOutputFlags,
				kvx.WithOutputContext(ctx),
				kvx.WithOutputNoColor(cliParams != nil && cliParams.NoColor),
				kvx.WithOutputAppName(activeBin+" secrets list"),
				kvx.WithOutputDisplaySchemaJSON(secretsListSchemaJSON),
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputColumnOrder([]string{"name", "type", "description", "updatedAt"}),
				kvx.WithOutputColumnHints(secretsListColumnHints),
			)

			isQuietFormat := kvx.IsQuietFormat(kvxOpts.Format)
			if len(items) == 0 &&
				!kvx.IsStructuredFormat(kvxOpts.Format) &&
				!isQuietFormat &&
				kvxOpts.Format != kvx.OutputFormatTest &&
				!opts.Interactive &&
				opts.Expression == "" &&
				opts.Where == "" {
				w.EmptyState("No secrets found.", fmt.Sprintf("Run '%s secrets set <name>' to add one.", activeBin))
				return nil
			}

			if err := kvxOpts.Write(items); err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.GeneralError)
			}
			return nil
		},
	}

	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)
	prevPreRunE := cmd.PreRunE
	cmd.PreRunE = func(cmd *cobra.Command, args []string) error {
		if prevPreRunE != nil {
			if err := prevPreRunE(cmd, args); err != nil {
				if w := writer.FromContext(cmd.Context()); w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
		}
		return nil
	}
	cmd.Flags().BoolVarP(&opts.All, "all", "a", false, "Include internal secrets (e.g. auth tokens)")

	return cmd
}
