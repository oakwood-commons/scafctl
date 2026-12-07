// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// RemovedPluginItem represents a single removed or planned plugin in structured output.
type RemovedPluginItem struct {
	Name string `json:"name" yaml:"name" doc:"Plugin name" maxLength:"255" example:"exec"`
	Kind string `json:"kind" yaml:"kind" doc:"Plugin kind (provider or auth-handler)" maxLength:"32" example:"provider"`
	Dir  string `json:"dir" yaml:"dir" doc:"Cache directory path" maxLength:"4096" example:"/home/user/.cache/scafctl/plugins/exec"`
}

// RemoveResult is the structured result envelope for 'plugins remove'.
type RemoveResult struct {
	Plugins        []RemovedPluginItem `json:"plugins" yaml:"plugins" doc:"Removed or planned plugin cache entries" maxItems:"1000"`
	Count          int                 `json:"count" yaml:"count" doc:"Number of removed or planned entries" maximum:"1000" example:"1"`
	DryRun         bool                `json:"dryRun,omitempty" yaml:"dryRun,omitempty" doc:"Whether this was a dry run"`
	LogoutHandlers []string            `json:"logoutHandlers,omitempty" yaml:"logoutHandlers,omitempty" doc:"Auth handlers whose stored tokens remain unaffected" maxItems:"100"`
}

var removeColumnHints = map[string]tui.ColumnHint{
	"name": {DisplayName: "Name", MaxWidth: 48, Priority: 20, Required: true},
	"kind": {DisplayName: "Kind", MaxWidth: 14, Priority: 16, Required: true},
	"dir":  {DisplayName: "Directory", MaxWidth: 34, Priority: 8, Flex: true},
}

// RemoveOptions holds options for the remove command.
type RemoveOptions struct {
	CliParams *settings.Run
	IOStreams *terminal.IOStreams
	CacheDir  string
	Kind      string
	DryRun    bool
	flags.KvxOutputFlags
}

// CommandRemove creates the remove subcommand.
func CommandRemove(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binName := resolveBinaryName(cliParams)
	opts := &RemoveOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binName + " plugins remove"},
	}

	cmd := &cobra.Command{
		Use:          "remove <plugin-name ...>",
		Aliases:      []string{"uninstall", "rm", "delete"},
		Short:        "Remove cached plugin binaries",
		SilenceUsage: true,
		Long: strings.ReplaceAll(heredoc.Doc(`
			Remove cached provider and auth-handler plugin binaries from the local
			plugin cache. Removes all cached versions and platforms for each named
			plugin.

			When --kind is omitted, removes all cached plugin kinds matching the
			given name (for example, both the provider and auth-handler binaries
			for 'github' when both are cached). Pass --kind provider or
			--kind auth-handler to remove only one kind.

			Note: removing an auth-handler plugin binary does not remove stored
			credentials. Use 'scafctl auth logout <handler>' to clear tokens first
			if needed.

			Examples:
			  # Remove a cached plugin by name
			  scafctl plugins remove exec

			  # Remove a cached auth-handler plugin
			  scafctl plugins remove entra

			  # Remove only the auth-handler binary for a dual-kind plugin
			  scafctl plugins remove github --kind auth-handler

			  # Preview what would be removed without deleting
			  scafctl plugins remove github --dry-run
		`), settings.CliBinaryName, binName),
		Args: cobra.MinimumNArgs(1),
		ValidArgsFunction: func(_ *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
			return completeCachedPluginNames(opts.CacheDir, binName, opts.Kind, args), cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			w := writer.FromContext(cmd.Context())
			if w == nil {
				w = writer.New(ioStreams, cliParams)
			}
			ctx := writer.WithWriter(cmd.Context(), w)
			if cliParams != nil {
				ctx = settings.IntoContext(ctx, cliParams)
			}
			opts.FormatExplicit = cmd.Flags().Changed("output")
			opts.AppName = resolveBinaryName(cliParams) + " plugins remove"
			return runRemove(ctx, opts, args)
		},
	}

	cmd.Flags().StringVar(&opts.Kind, "kind", "", "Plugin kind: provider or auth-handler (default: all cached kinds matching name)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview what would be removed without deleting")
	cmd.Flags().StringVar(&opts.CacheDir, "cache-dir", "", fmt.Sprintf("Plugin cache directory (default: $XDG_CACHE_HOME/%s/plugins/)", path))
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

func completeCachedPluginNames(cacheDir, binName, kindFilter string, existing []string) []string {
	if cacheDir == "" {
		cacheDir = settings.PluginCacheDirFor(binName)
	}
	cached, err := plugin.NewCache(cacheDir).List()
	if err != nil {
		return nil
	}
	taken := make(map[string]bool, len(existing))
	for _, a := range existing {
		taken[a] = true
	}
	seen := make(map[string]bool)
	for _, p := range cached {
		bareName, kind := plugin.PluginKindFromCacheKey(p.Name)
		if kindFilter != "" && string(kind) != kindFilter {
			continue
		}
		if !taken[bareName] {
			seen[bareName] = true
		}
	}
	names := make([]string, 0, len(seen))
	for n := range seen {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func runRemove(ctx context.Context, opts *RemoveOptions, args []string) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if len(args) == 0 {
		err := fmt.Errorf("at least one plugin name is required")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	binName := resolveBinaryName(opts.CliParams)
	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = settings.PluginCacheDirFor(binName)
	}

	summary, err := plugin.NewCache(cacheDir).RemovePlugins(ctx, plugin.RemoveOptions{
		Names:      args,
		Kind:       opts.Kind,
		DryRun:     opts.DryRun,
		BinaryName: binName,
	})
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GetCode(err))
	}

	appName := opts.AppName
	if appName == "" {
		appName = binName + " plugins remove"
	}
	kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
		kvx.WithIOStreams(opts.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(opts.CliParams != nil && opts.CliParams.NoColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputColumnOrder([]string{"name", "kind", "dir"}),
		kvx.WithOutputColumnHints(removeColumnHints),
	)

	if cmdutil.ShouldUseKvx(kvxOpts) {
		items := make([]RemovedPluginItem, 0, len(summary.Targets))
		for _, t := range summary.Targets {
			items = append(items, RemovedPluginItem{
				Name: t.Name,
				Kind: string(t.Kind),
				Dir:  t.Dir,
			})
		}
		if kvxOpts.Where != "" {
			filtered, filterErr := kvx.FilterSliceWhere(kvxOpts.Where, items, nil)
			if filterErr != nil {
				w.Errorf("%v", filterErr)
				return exitcode.WithCode(filterErr, exitcode.InvalidInput)
			}
			items = filtered
			kvxOpts.Where = ""
		}
		res := RemoveResult{
			Plugins:        items,
			Count:          len(items),
			DryRun:         opts.DryRun,
			LogoutHandlers: summary.LogoutHandlers,
		}
		if writeErr := cmdutil.WriteKvxResult(kvxOpts, res); writeErr != nil {
			w.Errorf("%v", writeErr)
			return exitcode.WithCode(writeErr, exitcode.GeneralError)
		}
		return nil
	}

	if opts.DryRun {
		w.Infof("Dry run: would remove %d cached plugin(s):", len(summary.Targets))
		for _, t := range summary.Targets {
			w.Sublinef("%s (%s) -> %s", t.Name, t.Kind, t.Dir)
		}
		return nil
	}

	for _, t := range summary.Targets {
		switch t.Kind {
		case solution.PluginKindProvider:
			w.Successf("Provider plugin %q removed from cache.", t.Name)
		case solution.PluginKindAuthHandler:
			w.Successf("Auth-handler plugin %q removed from cache.", t.Name)
		}
	}
	for _, handlerName := range summary.LogoutHandlers {
		w.Infof("Stored credentials are not affected. Use '%s auth logout %s' to clear tokens.", binName, handlerName)
	}

	return nil
}
