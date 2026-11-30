// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package plugins provides commands for managing scafctl plugins.
package plugins

import (
	"context"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/spf13/cobra"
)

// CommandPlugins creates the plugins command group.
func CommandPlugins(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	binName := resolveBinaryName(cliParams)

	cmd := cmdutil.MakeHelpOnlyGroup(&cobra.Command{
		Use:          "plugins",
		Aliases:      []string{"plugin"},
		Short:        fmt.Sprintf("Manage %s plugins", path),
		SilenceUsage: true,
		Long: strings.ReplaceAll(heredoc.Doc(`
			Manage scafctl plugins.

			Plugins extend scafctl with additional providers and auth handlers
			distributed as binary artifacts through OCI catalogs.

			Commands:
			  search   - Search catalogs for installable plugins
			  install  - Pre-fetch provider and auth-handler plugin binaries
			  remove   - Remove cached plugin binaries
			  list     - List cached plugin binaries
			  update   - Update cached plugins to newer versions
			  prune    - Remove old cached plugin versions
		`), settings.CliBinaryName, binName),
	})

	cmd.AddCommand(CommandSearch(cliParams, ioStreams, path))
	cmd.AddCommand(CommandInstall(cliParams, ioStreams, path))
	cmd.AddCommand(CommandRemove(cliParams, ioStreams, path))
	cmd.AddCommand(CommandList(cliParams, ioStreams, path))
	cmd.AddCommand(CommandUpdate(cliParams, ioStreams, path))
	cmd.AddCommand(CommandPrune(cliParams, ioStreams, path))

	return cmd
}

func resolveBinaryName(cliParams *settings.Run) string {
	if cliParams != nil && cliParams.BinaryName != "" {
		return cliParams.BinaryName
	}
	return settings.CliBinaryName
}

func descriptorCacheFor(binaryName string) *plugin.DescriptorCache {
	return plugin.NewDescriptorCache(
		filepath.Join(settings.CacheDirFor(binaryName), paths.ProviderSchemaCacheDirName),
		0,
	)
}

func authHandlerInfoCacheFor(binaryName string) *plugin.AuthHandlerInfoCache {
	return plugin.NewAuthHandlerInfoCacheFor(binaryName, 0)
}

func isDefaultPluginCacheDir(cacheDir, binaryName string) bool {
	return plugin.IsDefaultPluginCacheDir(cacheDir, binaryName)
}

func resolveAuthHandlerLogoutNames(ctx context.Context, primaryName string, extraNames ...string) []string {
	return plugin.ResolveAuthHandlerLogoutNames(ctx, primaryName, extraNames...)
}

func invalidateAuthHandlerInfoAliases(ctx context.Context, authInfoCache *plugin.AuthHandlerInfoCache, names ...string) {
	plugin.InvalidateAuthHandlerInfoAliases(ctx, authInfoCache, names...)
}

func invalidateProviderDescriptorAliases(ctx context.Context, descCache *plugin.DescriptorCache, names ...string) {
	plugin.InvalidateProviderDescriptorAliases(ctx, descCache, names...)
}

func expandPluginCacheKeys(ctx context.Context, rawName, kindFilter string) []string {
	return plugin.ExpandPluginCacheKeys(ctx, rawName, kindFilter)
}

func releaseFetchResults(results []plugin.FetchResult) {
	plugin.ReleaseFetchResults(results)
}

// writeEmptySliceResults writes [] to real stdout for structured, interactive,
// and expression modes, and routes human/quiet modes through an io.Discard stream
// so unsupported formats (-o test) and malformed --where filters still fail validation
// without rendering an empty kvx table on stdout.
func writeEmptySliceResults[T any](kvxOpts *kvx.OutputOptions) error {
	if kvxOpts == nil {
		return nil
	}
	if kvx.IsStructuredFormat(kvxOpts.Format) || kvxOpts.Interactive || kvxOpts.Expression != "" {
		return kvxOpts.Write([]T{})
	}
	discardOpts := *kvxOpts
	discardStreams := &terminal.IOStreams{Out: io.Discard, ErrOut: io.Discard}
	if kvxOpts.IOStreams != nil {
		cp := *kvxOpts.IOStreams
		cp.Out = io.Discard
		discardStreams = &cp
	}
	discardOpts.IOStreams = discardStreams
	return discardOpts.Write([]T{})
}
