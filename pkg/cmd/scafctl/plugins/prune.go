// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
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

// PruneOptions holds options for the prune command.
type PruneOptions struct {
	CliParams *settings.Run
	IOStreams *terminal.IOStreams
	CacheDir  string
	Kind      string
	Keep      int
	All       bool
	Force     bool
	DryRun    bool
	flags.KvxOutputFlags
}

// pruneResultItem is the display-friendly representation of a pruned entry.
type pruneResultItem struct {
	Name      string `json:"name" yaml:"name"`
	Kind      string `json:"kind" yaml:"kind"`
	Version   string `json:"version" yaml:"version"`
	Platform  string `json:"platform" yaml:"platform"`
	Size      int64  `json:"size" yaml:"size"`
	SizeHuman string `json:"sizeHuman" yaml:"sizeHuman"`
}

// pruneColumnHints controls table column display for prune results.
var pruneColumnHints = map[string]tui.ColumnHint{
	"name":      {DisplayName: "Name", MaxWidth: 40, Priority: 20, Required: true},
	"kind":      {DisplayName: "Kind", MaxWidth: 14, Priority: 16, Required: true},
	"version":   {DisplayName: "Version", MaxWidth: 15, Priority: 12},
	"platform":  {DisplayName: "Platform", MaxWidth: 15, Priority: 8},
	"sizeHuman": {DisplayName: "Size", MaxWidth: 10, Priority: 6, Align: "right"},
	"size":      {Hidden: true},
}

// CommandPrune creates the prune subcommand.
func CommandPrune(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binName := resolveBinaryName(cliParams)
	opts := &PruneOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binName},
	}

	cmd := &cobra.Command{
		Use:          "prune [plugin-name ...]",
		Short:        "Remove old cached plugin versions",
		SilenceUsage: true,
		Long: strings.ReplaceAll(heredoc.Doc(`
			Remove old cached provider and auth-handler plugin versions, keeping
			only the most recent version(s) per plugin.

			By default, keeps the latest version of each plugin and removes
			all older versions. Use --keep to retain more versions, or --kind
			to prune only provider or auth-handler plugins.

			Examples:
			  # Remove old versions, keep latest per plugin
			  scafctl plugins prune

			  # Prune specific plugins only
			  scafctl plugins prune exec github entra

			  # Prune only auth-handler plugins
			  scafctl plugins prune --kind auth-handler

			  # Keep 2 most recent versions
			  scafctl plugins prune --keep 2

			  # Preview what would be removed
			  scafctl plugins prune --dry-run

			  # Remove everything (empty the cache)
			  scafctl plugins prune --all --force
		`), settings.CliBinaryName, binName),
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			w := writer.FromContext(cmd.Context())
			if w == nil {
				w = writer.New(ioStreams, cliParams)
			}
			ctx := writer.WithWriter(cmd.Context(), w)

			kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(ctx),
				kvx.WithOutputNoColor(cliParams != nil && cliParams.NoColor),
				kvx.WithOutputColumnHints(pruneColumnHints),
				kvx.WithOutputColumnOrder([]string{"name", "kind", "version", "platform", "sizeHuman"}),
			)

			return runPrune(ctx, opts, args, kvxOpts)
		},
	}

	cmd.Flags().IntVar(&opts.Keep, "keep", 1, "Number of versions to retain per plugin")
	cmd.Flags().StringVar(&opts.Kind, "kind", "", "Filter by plugin kind: provider or auth-handler")
	cmd.Flags().BoolVar(&opts.All, "all", false, "Remove ALL cached plugins (requires --force)")
	cmd.Flags().BoolVar(&opts.Force, "force", false, "Skip confirmation for destructive operations")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Preview without deleting")
	cmd.Flags().StringVar(&opts.CacheDir, "cache-dir", "", fmt.Sprintf("Plugin cache directory (default: $XDG_CACHE_HOME/%s/plugins/)", path))
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

func runPrune(ctx context.Context, opts *PruneOptions, args []string, kvxOpts *kvx.OutputOptions) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	if opts.Kind != "" && !solution.PluginKind(opts.Kind).IsValid() {
		err := fmt.Errorf("invalid plugin kind %q (valid: provider, auth-handler)", opts.Kind)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	var expandedArgs []string
	seenArgs := make(map[string]bool, len(args))
	for _, arg := range args {
		bare, _ := plugin.PluginKindFromCacheKey(arg)
		if !plugin.IsValidPluginSegment(arg) || !plugin.IsValidPluginSegment(bare) {
			err := fmt.Errorf("invalid plugin name %q: must be a single path segment", arg)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		cands := expandPluginCacheKeys(ctx, arg, opts.Kind)
		if len(cands) == 0 {
			err := fmt.Errorf("plugin %q conflicts with --kind %s", arg, opts.Kind)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		for _, cand := range cands {
			if !seenArgs[cand] {
				seenArgs[cand] = true
				expandedArgs = append(expandedArgs, cand)
			}
		}
	}

	binaryName := resolveBinaryName(opts.CliParams)
	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = settings.PluginCacheDirFor(binaryName)
	}

	cache := plugin.NewCache(cacheDir)
	quietOutput := kvxOpts != nil && kvx.IsQuietFormat(kvxOpts.Format)

	pruneOpts := plugin.PruneOptions{
		Keep:  opts.Keep,
		Names: expandedArgs,
		Kind:  opts.Kind,
		All:   opts.All,
		Force: opts.Force,
	}

	summary, err := cache.Prune(pruneOpts, opts.DryRun)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GetCode(err))
	}

	if !opts.DryRun && len(summary.Removed) > 0 && isDefaultPluginCacheDir(cacheDir, binaryName) {
		descCache := descriptorCacheFor(binaryName)
		authInfoCache := authHandlerInfoCacheFor(binaryName)
		if opts.All {
			if opts.Kind == "" || opts.Kind == string(solution.PluginKindProvider) {
				descCache.InvalidateAll()
			}
			if opts.Kind == "" || opts.Kind == string(solution.PluginKindAuthHandler) {
				authInfoCache.InvalidateAll()
			}
		} else {
			for _, r := range summary.Removed {
				switch solution.PluginKind(r.Kind) {
				case solution.PluginKindProvider:
					invalidateProviderDescriptorAliases(ctx, descCache, r.Name)
				case solution.PluginKindAuthHandler:
					invalidateAuthHandlerInfoAliases(ctx, authInfoCache, r.Name)
				}
			}
		}
	}

	if len(summary.Removed) == 0 && len(summary.Skipped) == 0 {
		if !quietOutput {
			w.PlainStderrf("Nothing to prune — cache is already clean.")
		}
		return writeEmptySliceResults[pruneResultItem](kvxOpts)
	}

	if len(summary.Removed) == 0 && len(summary.Skipped) > 0 {
		if !quietOutput {
			for _, s := range summary.Skipped {
				if s.Version != "" {
					w.WarnStderrf("Skipped %s@%s (%s): %s", s.Name, s.Version, s.Platform, s.Reason)
				} else {
					w.WarnStderrf("Skipped %s: %s", s.Name, s.Reason)
				}
			}
			w.PlainStderrf("Nothing pruned — all targets are locked or in use.")
		}
		return writeEmptySliceResults[pruneResultItem](kvxOpts)
	}

	items := make([]pruneResultItem, 0, len(summary.Removed))
	for _, r := range summary.Removed {
		items = append(items, pruneResultItem{
			Name:      r.Name,
			Kind:      r.Kind,
			Version:   r.Version,
			Platform:  r.Platform,
			Size:      r.Size,
			SizeHuman: formatBytes(r.Size),
		})
	}

	if opts.DryRun && !quietOutput {
		w.PlainStderrf("Dry run: would remove %d version(s), freeing %s:", len(summary.Removed), formatBytes(summary.TotalFreed))
	}

	if err := kvxOpts.Write(items); err != nil {
		return fmt.Errorf("rendering output: %w", err)
	}

	if !opts.DryRun && !quietOutput {
		w.PlainStderrf("Pruned %d version(s), freed %s.", len(summary.Removed), formatBytes(summary.TotalFreed))
	}

	if !quietOutput {
		for _, s := range summary.Skipped {
			if s.Version != "" {
				w.WarnStderrf("Skipped %s@%s (%s): %s", s.Name, s.Version, s.Platform, s.Reason)
			} else {
				w.WarnStderrf("Skipped %s: %s", s.Name, s.Reason)
			}
		}
	}

	return nil
}
