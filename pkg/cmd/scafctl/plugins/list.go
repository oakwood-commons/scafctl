// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package plugins

import (
	"context"
	_ "embed"
	"fmt"
	"sort"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/Masterminds/semver/v3"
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

//go:embed plugins_list_schema.json
var pluginsListSchemaJSON []byte

// ListDisplaySchemaJSON returns the embedded kvx display schema for plugins list.
func ListDisplaySchemaJSON() []byte { return pluginsListSchemaJSON }

// ListOptions holds options for the list command.
type ListOptions struct {
	BinaryName  string
	CliParams   *settings.Run
	IOStreams   *terminal.IOStreams
	CacheDir    string
	Kind        string
	AllVersions bool
	flags.KvxOutputFlags
}

// pluginListItem is the display-friendly representation of a cached plugin.
// The path, size, and registryHash fields are hidden in table view via column hints.
// sizeHuman provides a human-readable size for table display; both size and
// sizeHuman appear in JSON/YAML output.
type pluginListItem struct {
	Name         string `json:"name" yaml:"name"`
	Kind         string `json:"kind" yaml:"kind"`
	Version      string `json:"version" yaml:"version"`
	Platform     string `json:"platform" yaml:"platform"`
	Size         int64  `json:"size" yaml:"size"`
	SizeHuman    string `json:"sizeHuman" yaml:"sizeHuman"`
	Path         string `json:"path" yaml:"path"`
	RegistryHash string `json:"registryHash,omitempty" yaml:"registryHash,omitempty"`
}

// pluginListColumnHints controls table column display for plugins list.
var pluginListColumnHints = map[string]tui.ColumnHint{
	"name":         {DisplayName: "Name", MaxWidth: 40, Priority: 20, Required: true},
	"kind":         {DisplayName: "Kind", MaxWidth: 14, Priority: 16, Required: true},
	"version":      {DisplayName: "Version", MaxWidth: 14, Priority: 12},
	"platform":     {DisplayName: "Platform", MaxWidth: 15, Priority: 8},
	"sizeHuman":    {DisplayName: "Size", MaxWidth: 10, Priority: 6, Align: "right"},
	"size":         {Hidden: true},
	"path":         {Hidden: true},
	"registryHash": {Hidden: true},
}

// CommandList creates the list subcommand.
func CommandList(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binName := resolveBinaryName(cliParams)
	opts := &ListOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binName + " plugins list"},
	}

	cmd := &cobra.Command{
		Use:          "list",
		Aliases:      []string{"ls"},
		Short:        "List cached plugin binaries",
		SilenceUsage: true,
		Long: strings.ReplaceAll(heredoc.Doc(`
			List plugin binaries stored in the local plugin cache.

			Shows the name, kind (provider or auth-handler), version, platform,
			and size for each cached binary. Use --kind to filter by plugin kind,
			or -i/--interactive to browse cached plugins in an interactive TUI.

			This command shows the remote download cache only (plugins fetched
			from OCI registries). To see locally-built artifacts created with
			'scafctl package plugin', use:
			  scafctl catalog list --kind provider --pre-release --all-versions

			By default, only the latest cached version of each plugin (per name,
			kind, and platform) is shown. Use --all-versions (or its alias --all)
			to show every cached version.

			Examples:
			  # List the latest cached version of each plugin
			  scafctl plugins list

			  # Filter to cached auth-handler plugins
			  scafctl plugins list --kind auth-handler

			  # Browse cached plugins interactively
			  scafctl plugins list -i

			  # List every cached version of every plugin
			  scafctl plugins list --all-versions

			  # List in JSON format
			  scafctl plugins list -o json
		`), settings.CliBinaryName, binName),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			w := writer.FromContext(cmd.Context())
			if w == nil {
				w = writer.New(ioStreams, cliParams)
			}
			ctx := writer.WithWriter(cmd.Context(), w)
			kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(ctx),
				kvx.WithOutputNoColor(cliParams != nil && cliParams.NoColor),
				kvx.WithOutputAppName(binName+" plugins list"),
				kvx.WithOutputDisplaySchemaJSON(pluginsListSchemaJSON),
				kvx.WithOutputColumnHints(pluginListColumnHints),
				kvx.WithOutputColumnOrder([]string{"name", "kind", "version", "platform", "sizeHuman"}),
			)

			opts.BinaryName = binName

			return runList(ctx, opts, kvxOpts)
		},
	}

	cmd.Flags().StringVar(&opts.CacheDir, "cache-dir", "", fmt.Sprintf("Plugin cache directory (default: $XDG_CACHE_HOME/%s/plugins/)", path))
	cmd.Flags().StringVar(&opts.Kind, "kind", "", "Filter by plugin kind: provider or auth-handler")
	cmd.Flags().BoolVar(&opts.AllVersions, "all-versions", false, "Show all cached versions instead of just the latest per plugin")
	cmd.Flags().BoolVar(&opts.AllVersions, "all", false, "Alias for --all-versions")
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

func runList(ctx context.Context, opts *ListOptions, kvxOpts *kvx.OutputOptions) error {
	if opts.BinaryName == "" {
		opts.BinaryName = settings.CliBinaryName
	}

	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	if opts.Kind != "" && !solution.PluginKind(opts.Kind).IsValid() {
		err := fmt.Errorf("invalid plugin kind %q (valid: provider, auth-handler)", opts.Kind)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	cacheDir := opts.CacheDir
	if cacheDir == "" {
		cacheDir = settings.PluginCacheDirFor(opts.BinaryName)
	}
	cache := plugin.NewCache(cacheDir)
	cached, err := cache.List()
	if err != nil {
		err = fmt.Errorf("failed to list cached plugins: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GetCode(err))
	}

	quietOutput := kvxOpts != nil && kvx.IsQuietFormat(kvxOpts.Format)

	// Deduplicate per cache-key+platform first so provider "github" and
	// auth-handler "auth-handler-github" remain distinct before stripping prefixes.
	cached = plugin.SortAndDedupeLatest(cached, opts.AllVersions)

	items := make([]pluginListItem, 0, len(cached))
	for _, p := range cached {
		bareName, kind := plugin.PluginKindFromCacheKey(p.Name)
		if opts.Kind != "" && string(kind) != opts.Kind {
			continue
		}
		items = append(items, pluginListItem{
			Name:         bareName,
			Kind:         string(kind),
			Version:      p.Version,
			Platform:     p.Platform,
			Size:         p.Size,
			SizeHuman:    formatBytes(p.Size),
			Path:         p.Path,
			RegistryHash: p.RegistryHash,
		})
	}

	if len(items) == 0 {
		skipStderrNotice := kvxOpts != nil && (quietOutput ||
			kvx.IsStructuredFormat(kvxOpts.Format) ||
			kvxOpts.Format == kvx.OutputFormatTest ||
			kvxOpts.Interactive ||
			kvxOpts.Expression != "" ||
			kvxOpts.Where != "")
		if !skipStderrNotice {
			if opts.Kind != "" {
				w.EmptyState(
					fmt.Sprintf("No %s plugins cached.", opts.Kind),
					fmt.Sprintf("Use '%s plugins install' to fetch plugins.", opts.BinaryName),
				)
			} else {
				w.EmptyState(
					"No plugins cached.",
					fmt.Sprintf("Use '%s plugins install' to fetch plugins.", opts.BinaryName),
				)
				w.PlainStderrf("To see locally-built artifacts: %s catalog list --kind provider --pre-release --all-versions", opts.BinaryName)
			}
		}
		return writeEmptySliceResults[pluginListItem](kvxOpts)
	}

	sortPluginListItems(items)

	return kvxOpts.Write(items)
}

func sortPluginListItems(items []pluginListItem) {
	sort.Slice(items, func(i, j int) bool {
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		if items[i].Kind != items[j].Kind {
			return items[i].Kind < items[j].Kind
		}
		vi, iErr := semver.NewVersion(items[i].Version)
		vj, jErr := semver.NewVersion(items[j].Version)
		switch {
		case iErr == nil && jErr == nil:
			if !vi.Equal(vj) {
				return vi.GreaterThan(vj)
			}
		case iErr == nil:
			return true
		case jErr == nil:
			return false
		default:
			if items[i].Version != items[j].Version {
				return items[i].Version > items[j].Version
			}
		}
		if items[i].Platform != items[j].Platform {
			return items[i].Platform < items[j].Platform
		}
		if items[i].RegistryHash != items[j].RegistryHash {
			return items[i].RegistryHash < items[j].RegistryHash
		}
		return items[i].Path < items[j].Path
	})
}

// formatBytes formats a byte count as a human-readable string (KB, MB, GB).
func formatBytes(b int64) string {
	const (
		kb = 1024
		mb = kb * 1024
		gb = mb * 1024
	)
	switch {
	case b >= gb:
		return fmt.Sprintf("%.1f GB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%.1f MB", float64(b)/float64(mb))
	case b >= kb:
		return fmt.Sprintf("%.1f KB", float64(b)/float64(kb))
	default:
		return fmt.Sprintf("%d B", b)
	}
}
