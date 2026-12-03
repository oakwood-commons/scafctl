// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// RemoveOptions holds options for the remove command.
type RemoveOptions struct {
	CliParams *settings.Run
	IOStreams *terminal.IOStreams
	CacheDir  string
	Kind      string
	DryRun    bool
}

// CommandRemove creates the remove subcommand.
func CommandRemove(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binName := resolveBinaryName(cliParams)
	opts := &RemoveOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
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
			return runRemove(ctx, opts, args)
		},
	}

	cmd.Flags().StringVar(&opts.Kind, "kind", "", "Plugin kind: provider or auth-handler (default: all cached kinds matching name)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview what would be removed without deleting")
	cmd.Flags().StringVar(&opts.CacheDir, "cache-dir", "", fmt.Sprintf("Plugin cache directory (default: $XDG_CACHE_HOME/%s/plugins/)", path))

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
		return err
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
