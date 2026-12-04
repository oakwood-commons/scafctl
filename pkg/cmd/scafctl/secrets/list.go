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
	"name":        {MaxWidth: 28, Priority: 10},
	"type":        {MaxWidth: 10, Priority: 8},
	"description": {MaxWidth: 30, Priority: 9, Flex: true},
	"updatedAt":   {MaxWidth: 20, Priority: 6, DisplayName: "updated"},
	"tags":        {Hidden: true},
	"createdAt":   {Hidden: true},
}

// listOptions holds the options for the list command.
type listOptions struct {
	flags.KvxOutputFlags
	All  bool
	Tags []string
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
				"Use repeatable --tag key=value flags or -w/--where CEL expressions to filter results.",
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

			parsedTags, err := secrets.ParseTagFilters(opts.Tags)
			if err != nil {
				w.Errorf("%v", err)
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			activeBin := effectiveBinaryName(cliParams)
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
			items = secrets.FilterSecretItemsByTags(items, parsedTags)

			kvxOpts := flags.ToKvxOutputOptionsFromCmd(cmd, &opts.KvxOutputFlags,
				kvx.WithOutputContext(ctx),
				kvx.WithOutputNoColor(cliParams != nil && cliParams.NoColor),
				kvx.WithOutputAppName(activeBin+" secrets list"),
				kvx.WithOutputDisplaySchemaJSON(secretsListSchemaJSON),
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputColumnOrder([]string{"name", "type", "description", "updatedAt"}),
				kvx.WithOutputColumnHints(secretsListColumnHints),
				kvx.WithOutputColumnarMode(tui.ColumnarModeAlways),
			)

			isQuiet := (cliParams != nil && cliParams.IsQuiet) || kvx.IsQuietFormat(kvxOpts.Format)
			showEmptyNotice := len(items) == 0 &&
				!kvx.IsStructuredFormat(kvxOpts.Format) &&
				!isQuiet &&
				!opts.Interactive &&
				opts.Expression == "" &&
				opts.Where == ""
			if showEmptyNotice {
				w.PlainStderr("No secrets found.")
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
	cmd.Flags().StringArrayVarP(&opts.Tags, "tag", "t", nil, "Filter secrets by metadata tag in key=value format (repeatable; all must match)")

	return cmd
}
