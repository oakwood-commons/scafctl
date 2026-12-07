// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package authhandler implements the 'get auth-handler' resource inspection command.
package authhandler

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/auth/handlerinfo"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed authhandler_schema.json
var authHandlerDisplaySchema []byte

//go:embed authhandler_detail_schema.json
var authHandlerDetailSchema []byte

// DisplaySchemaJSON returns the embedded list/TUI display schema JSON.
func DisplaySchemaJSON() []byte { return authHandlerDisplaySchema }

// DetailSchemaJSON returns the embedded single-handler detail schema JSON.
func DetailSchemaJSON() []byte { return authHandlerDetailSchema }

// authHandlerTableSchema defines flat row properties for table and text views.
var authHandlerTableSchema = []byte(`{
	"type": "array",
	"items": {
		"type": "object",
		"required": ["name", "status", "source"],
		"properties": {
			"name":         { "type": "string", "title": "Name", "maxLength": 48 },
			"displayName":  { "type": "string", "title": "Display Name", "maxLength": 28 },
			"status":       { "type": "string", "title": "Status", "maxLength": 12 },
			"source":       { "type": "string", "title": "Source", "maxLength": 14 },
			"version":      { "type": "string", "title": "Version", "maxLength": 12 },
			"flows":        { "type": "string", "title": "Flows", "maxLength": 40 },
			"capabilities": { "type": "string", "deprecated": true },
			"hint":         { "type": "string", "deprecated": true }
		}
	}
}`)

func listColumnHints() map[string]tui.ColumnHint {
	return map[string]tui.ColumnHint{
		"name":         {DisplayName: "Name", MaxWidth: 48, Priority: 20, Required: true},
		"displayName":  {DisplayName: "Display Name", MaxWidth: 28, Priority: 8},
		"status":       {DisplayName: "Status", MaxWidth: 12, Priority: 18, Required: true, Format: "status"},
		"source":       {DisplayName: "Source", MaxWidth: 14, Priority: 16},
		"version":      {DisplayName: "Version", MaxWidth: 12, Priority: 6},
		"flows":        {DisplayName: "Flows", MaxWidth: 30, Flex: true, Priority: 12},
		"capabilities": {Hidden: true},
		"hint":         {Hidden: true},
	}
}

// Options holds configuration for auth-handler listing and detail rendering,
// shared by 'get auth-handler' and 'auth handlers'.
type Options struct {
	BinaryName    string
	AppNamePrefix string
	IOStreams     *terminal.IOStreams
	CliParams     *settings.Run

	flags.KvxOutputFlags

	// Catalog opts into querying local and configured remote catalogs for
	// uninstalled auth-handler artifacts.
	Catalog bool

	// authRegistry allows dependency injection in unit tests.
	authRegistry *auth.Registry
}

// CommandAuthHandler creates the 'get auth-handler' subcommand.
func CommandAuthHandler(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	options := &Options{}
	binName := cliParams.BinaryName
	if binName == "" {
		binName = settings.CliBinaryName
	}

	cCmd := &cobra.Command{
		Use:     "auth-handler [name]",
		Aliases: []string{"auth-handlers", "ah"},
		Short:   "List or inspect authentication handlers",
		Long: strings.ReplaceAll(heredoc.Doc(`
			List registered and available authentication handlers, or inspect a
			single handler in detail.

			Without arguments, shows static handler discovery metadata from all
			local and configured sources with zero network I/O:
			  - built-in: compiled into the CLI or embedder binary
			  - custom-oauth2: configured under auth.customOAuth2
			  - plugin: installed in the local plugin cache
			  - config: pinned under auth.handlers.<name>.plugin (not yet cached)
			  - catalog: official handlers (or catalog artifacts with --catalog)

			Use -c/--catalog to also query local and configured remote catalogs for
			additional uninstalled auth-handler artifacts.

			With a handler name argument, shows full metadata for that handler
			including supported authentication flows, capabilities, and live login status.
			Use 'scafctl auth status' to check live authentication state across all handlers.

			Examples:
			  # List all locally known and official auth handlers
			  scafctl get auth-handlers

			  # Browse auth handlers interactively
			  scafctl get auth-handlers -i

			  # Include uninstalled auth-handler artifacts from configured catalogs
			  scafctl get auth-handlers --catalog

			  # Filter to installed plugin handlers
			  scafctl get auth-handlers -w '_.source == "plugin"'

			  # Inspect a single auth handler (including live login status)
			  scafctl get auth-handler github

			  # Output auth handler details as JSON
			  scafctl get auth-handler github -o json
		`), settings.CliBinaryName, binName),
		SilenceUsage: true,
		Args:         cobra.MaximumNArgs(1),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			if len(args) > 0 {
				return nil, cobra.ShellCompDirectiveNoFileComp
			}
			names := handlerinfo.DiscoverNames(cmd.Context(), handlerinfo.Options{
				BinaryName:      binName,
				ScanPluginCache: true,
			})
			return names, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cCmd *cobra.Command, args []string) error {
			ctx := settings.IntoContext(cCmd.Context(), cliParams)

			options.IOStreams = ioStreams
			options.CliParams = cliParams
			options.BinaryName = binName
			options.AppName = binName

			if len(args) == 1 {
				return options.RunGetAuthHandler(ctx, args[0])
			}
			return options.RunListAuthHandlers(ctx)
		},
	}

	flags.AddKvxOutputFlagsToStruct(cCmd, &options.KvxOutputFlags)
	cCmd.Flags().BoolVarP(&options.Catalog, "catalog", "c", false, "Include uninstalled auth-handler artifacts from local and configured remote catalogs")

	return cCmd
}

func (o *Options) resolveBinaryName() string {
	if o.BinaryName != "" {
		return o.BinaryName
	}
	return settings.CliBinaryName
}

func (o *Options) resolveAppName() string {
	if o.AppNamePrefix != "" {
		return o.AppNamePrefix
	}
	return o.resolveBinaryName() + " get auth-handler"
}

func (o *Options) domainOptions() handlerinfo.Options {
	return handlerinfo.Options{
		AuthRegistry:    o.authRegistry,
		BinaryName:      o.resolveBinaryName(),
		IncludeCatalog:  o.Catalog,
		ScanPluginCache: true,
	}
}

// RunListAuthHandlers lists all discovered auth handlers.
func (o *Options) RunListAuthHandlers(ctx context.Context) error {
	binName := o.resolveBinaryName()
	appName := o.resolveAppName()

	details := handlerinfo.ListDetails(ctx, o.domainOptions())

	if o.Interactive {
		interactiveOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
			kvx.WithIOStreams(o.IOStreams),
			kvx.WithOutputContext(ctx),
			kvx.WithOutputNoColor(o.CliParams != nil && o.CliParams.NoColor),
			kvx.WithOutputAppName(appName),
			kvx.WithOutputDisplaySchemaJSON(authHandlerDisplaySchema),
		)
		if !kvx.IsStructuredFormat(interactiveOpts.Format) {
			return interactiveOpts.Write(details)
		}
	}

	summaries := make([]handlerinfo.Summary, 0, len(details))
	for _, d := range details {
		summaries = append(summaries, d.ToSummary())
	}

	outputOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(o.CliParams != nil && o.CliParams.NoColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputColumnOrder([]string{"name", "displayName", "status", "source", "version", "flows"}),
		kvx.WithOutputSchemaJSON(authHandlerTableSchema),
		kvx.WithOutputColumnHints(listColumnHints()),
	)
	if kvx.IsStructuredFormat(outputOpts.Format) {
		outputOpts.Interactive = false
	}

	if len(summaries) == 0 &&
		!kvx.IsStructuredFormat(outputOpts.Format) &&
		!kvx.IsQuietFormat(outputOpts.Format) &&
		outputOpts.Format != kvx.OutputFormatTest &&
		!o.Interactive &&
		o.Expression == "" &&
		o.Where == "" {
		if w := writer.FromContext(ctx); w != nil {
			w.EmptyState("No auth handlers found.", fmt.Sprintf("Pass '--catalog' or run '%s catalog list --kind auth-handler' to discover handlers.", binName))
		}
		return nil
	}

	if err := outputOpts.Write(summaries); err != nil {
		return err
	}

	if !o.Catalog &&
		!kvx.IsStructuredFormat(outputOpts.Format) &&
		!kvx.IsQuietFormat(outputOpts.Format) &&
		o.Expression == "" &&
		o.Where == "" {
		if w := writer.FromContext(ctx); w != nil {
			w.Plainln("")
			w.Infof("Tip: pass '--catalog' (or run '%s catalog list --kind auth-handler') to discover additional handlers from configured catalogs.", binName)
		}
	}

	return nil
}

// RunGetAuthHandler inspects a single auth handler by name.
func (o *Options) RunGetAuthHandler(ctx context.Context, name string) error {
	appName := o.resolveAppName()

	detail, err := handlerinfo.Get(ctx, name, o.domainOptions())
	if err != nil {
		msg := fmt.Errorf("auth handler %q not found", name)
		if !errors.Is(err, handlerinfo.ErrNotFound) {
			msg = err
		}
		if w := writer.FromContext(ctx); w != nil {
			w.Errorf("%v", msg)
		}
		return exitcode.WithCode(msg, exitcode.FileNotFound)
	}

	if o.Interactive {
		interactiveOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
			kvx.WithIOStreams(o.IOStreams),
			kvx.WithOutputContext(ctx),
			kvx.WithOutputNoColor(o.CliParams != nil && o.CliParams.NoColor),
			kvx.WithOutputAppName(appName),
			kvx.WithOutputDisplaySchemaJSON(authHandlerDisplaySchema),
		)
		if !kvx.IsStructuredFormat(interactiveOpts.Format) {
			return interactiveOpts.Write([]handlerinfo.Detail{*detail})
		}
	}

	if detail.Status == handlerinfo.StatusAvailable {
		outputOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
			kvx.WithIOStreams(o.IOStreams),
			kvx.WithOutputContext(ctx),
			kvx.WithOutputNoColor(o.CliParams != nil && o.CliParams.NoColor),
			kvx.WithOutputAppName(appName),
			kvx.WithOutputDisplaySchemaJSON(authHandlerDetailSchema),
			kvx.WithOutputColumnOrder([]string{"name", "displayName", "source", "status", "version", "loggedIn", "flows", "capabilities", "hint"}),
		)
		if kvx.IsStructuredFormat(outputOpts.Format) {
			outputOpts.Interactive = false
		}
		if flags.ShouldUseKvx(&o.KvxOutputFlags) || kvx.IsStructuredFormat(outputOpts.Format) || kvx.IsQuietFormat(outputOpts.Format) {
			return outputOpts.Write(detail)
		}
		if w := writer.FromContext(ctx); w != nil {
			w.Infof("Auth handler %q is available (%s) but not installed.", detail.Name, detail.Source)
			if detail.Hint != "" {
				w.Infof("%s", detail.Hint)
			}
		}
		return nil
	}

	outputOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(o.CliParams != nil && o.CliParams.NoColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputDisplaySchemaJSON(authHandlerDetailSchema),
		kvx.WithOutputColumnOrder([]string{"name", "displayName", "source", "status", "version", "loggedIn", "flows", "capabilities"}),
	)
	if kvx.IsStructuredFormat(outputOpts.Format) {
		outputOpts.Interactive = false
	}
	return outputOpts.Write(detail)
}
