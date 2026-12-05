// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package packagecmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/Masterminds/semver/v3"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/format"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// PluginPlatformItem describes one packaged platform binary in structured output.
type PluginPlatformItem struct {
	Platform string `json:"platform" yaml:"platform" doc:"Target OS/arch platform" maxLength:"64" example:"linux/amd64"`
	Size     int64  `json:"size" yaml:"size" doc:"Binary size in bytes" maximum:"10737418240" example:"12582912"`
}

// PluginPackageResult is the structured result envelope for 'package plugin'.
type PluginPackageResult struct {
	Name          string               `json:"name" yaml:"name" doc:"Plugin artifact name" maxLength:"255" example:"aws-provider"`
	Kind          string               `json:"kind" yaml:"kind" doc:"Plugin kind (provider or auth-handler)" maxLength:"32" example:"provider"`
	Version       string               `json:"version" yaml:"version" doc:"Semantic version" maxLength:"64" example:"1.0.0"`
	Reference     string               `json:"reference" yaml:"reference" doc:"Artifact reference (name@version)" maxLength:"320" example:"aws-provider@1.0.0"`
	Digest        string               `json:"digest" yaml:"digest" doc:"OCI image index digest" maxLength:"128" example:"sha256:..."`
	Catalog       string               `json:"catalog" yaml:"catalog" doc:"Local catalog path" maxLength:"4096" example:"/home/user/.local/share/scafctl/catalog"`
	PlatformCount int                  `json:"platformCount" yaml:"platformCount" doc:"Number of packaged platforms" maximum:"100" example:"2"`
	Platforms     []PluginPlatformItem `json:"platforms" yaml:"platforms" doc:"Packaged platform binaries" maxItems:"100"`
}

var pluginPackageColumnHints = map[string]tui.ColumnHint{
	"platform": {MaxWidth: 24, Priority: 10},
	"size":     {MaxWidth: 16, Priority: 9, Flex: true},
}

// PluginOptions holds options for the package plugin command.
type PluginOptions struct {
	Name      string
	Kind      string   // "provider" or "auth-handler"
	Version   string   // semver
	Platforms []string // e.g. ["linux/amd64=./bin/linux-amd64/my-plugin", "darwin/arm64=./bin/darwin-arm64/my-plugin"]
	Force     bool
	CliParams *settings.Run
	IOStreams *terminal.IOStreams
	flags.KvxOutputFlags
}

// CommandPackagePlugin creates the package plugin command.
func CommandPackagePlugin(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	binName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	}

	options := &PluginOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: binName + " package plugin"},
	}

	cmd := &cobra.Command{
		Use:          "plugin",
		Aliases:      []string{"plug", "p"},
		Short:        "Package a multi-platform plugin into the local catalog",
		SilenceUsage: true,
		Long: strings.ReplaceAll(heredoc.Doc(`
			Package one or more platform-specific plugin binaries into the local catalog
			as an OCI image index (multi-platform artifact).

			Each --platform flag maps a target platform to the local path of the pre-built
			binary for that platform. The format is:

			  --platform <os/arch>=<path>

			Supported platforms: linux/amd64, linux/arm64, darwin/amd64, darwin/arm64, windows/amd64, windows/arm64

			The resulting artifact is stored as an OCI image index (fat manifest) with one
			manifest per platform. At runtime, scafctl automatically selects the correct
			binary for the current OS and architecture.

			If only a single --platform is specified, the artifact is still stored as an
			image index for forward compatibility.

			Examples:
			  # Package a provider plugin for two platforms
			  scafctl package plugin --name aws-provider --kind provider --version 1.0.0 \
			    --platform linux/amd64=./dist/aws-provider-linux-amd64 \
			    --platform darwin/arm64=./dist/aws-provider-darwin-arm64

			  # Package an auth handler for all supported platforms
			  scafctl package plugin --name github-auth --kind auth-handler --version 2.1.0 \
			    --platform linux/amd64=./dist/github-auth-linux-amd64 \
			    --platform linux/arm64=./dist/github-auth-linux-arm64 \
			    --platform darwin/amd64=./dist/github-auth-darwin-amd64 \
			    --platform darwin/arm64=./dist/github-auth-darwin-arm64 \
			    --platform windows/amd64=./dist/github-auth-windows-amd64.exe

			  # Overwrite existing version
			  scafctl package plugin --name aws-provider --kind provider --version 1.0.0 \
			    --platform linux/amd64=./dist/aws-provider --force
		`), settings.CliBinaryName, binName),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			options.FormatExplicit = cmd.Flags().Changed("output")
			options.AppName = binName + " package plugin"
			return runPackagePlugin(cmd.Context(), options)
		},
	}

	cmd.Flags().StringVar(&options.Name, "name", "", "Plugin artifact name (required)")
	cmd.Flags().StringVar(&options.Kind, "kind", "provider", "Plugin kind: 'provider' or 'auth-handler'")
	cmd.Flags().StringVar(&options.Version, "version", "", "Semantic version (required)")
	cmd.Flags().StringArrayVar(&options.Platforms, "platform", nil,
		"Platform-to-binary mapping in os/arch=path format (can be specified multiple times)")
	cmd.Flags().BoolVar(&options.Force, "force", false, "Overwrite existing version")
	flags.AddKvxOutputFlagsToStruct(cmd, &options.KvxOutputFlags)

	_ = cmd.MarkFlagRequired("name")
	_ = cmd.MarkFlagRequired("version")
	_ = cmd.MarkFlagRequired("platform")

	return cmd
}

func runPackagePlugin(ctx context.Context, opts *PluginOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)
	if w == nil {
		params := opts.CliParams
		if params == nil {
			params = settings.NewCliParams()
		}
		w = writer.New(opts.IOStreams, params)
	}

	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	binName := settings.CliBinaryName
	if opts.CliParams != nil && opts.CliParams.BinaryName != "" {
		binName = opts.CliParams.BinaryName
	}
	appName := opts.AppName
	if appName == "" {
		appName = binName + " package plugin"
	}
	kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
		kvx.WithIOStreams(opts.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(opts.CliParams != nil && opts.CliParams.NoColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputColumnOrder([]string{"platform", "size"}),
		kvx.WithOutputColumnHints(pluginPackageColumnHints),
	)
	shouldKvx := cmdutil.ShouldUseKvx(kvxOpts)
	quiet := kvx.IsQuietFormat(kvxOpts.Format)

	// Validate name
	if !catalog.IsValidName(opts.Name) {
		w.Errorf("invalid name %q: must be lowercase alphanumeric with hyphens", opts.Name)
		return exitcode.Errorf("invalid name")
	}

	// Validate kind
	kind, err := catalog.ValidatePluginKind(opts.Kind)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.Errorf("invalid kind")
	}

	// Parse version
	version, err := semver.NewVersion(opts.Version)
	if err != nil {
		w.Errorf("invalid version %q: %v", opts.Version, err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Parse platform flag format and resolve paths
	platformPaths, err := parsePlatformFlags(opts.Platforms)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Validate and read platform binaries
	platformBinaries, err := catalog.ReadPlatformBinaries(ctx, platformPaths)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if !quiet {
		w.Stepf("Packaging %s@%s (%d platform(s))...", opts.Name, version.String(), len(platformBinaries))
	}

	// Build reference
	ref := catalog.Reference{
		Kind:    kind,
		Name:    opts.Name,
		Version: version,
	}

	// Open local catalog
	localCatalog, err := catalog.NewLocalCatalog(*lgr)
	if err != nil {
		w.Errorf("failed to open catalog: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	// Build annotations
	annotations := catalog.NewAnnotationBuilder().Build()

	// Store as multi-platform image index
	info, err := localCatalog.StoreMultiPlatform(ctx, ref, platformBinaries, annotations, opts.Force)
	if err != nil {
		if catalog.IsExists(err) {
			w.Errorf("%v\nUse --force to overwrite", err)
			return exitcode.WithCode(err, exitcode.CatalogError)
		}
		w.Errorf("failed to store plugin: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	lgr.V(1).Info("built multi-platform plugin",
		"name", info.Reference.Name,
		"version", info.Reference.Version.String(),
		"platforms", len(platformBinaries),
		"digest", info.Digest)

	if shouldKvx {
		platforms := make([]PluginPlatformItem, 0, len(platformBinaries))
		for _, pb := range platformBinaries {
			platforms = append(platforms, PluginPlatformItem{
				Platform: pb.Platform,
				Size:     int64(len(pb.Data)),
			})
		}
		if kvxOpts.Where != "" {
			filtered, filterErr := kvx.FilterSliceWhere(kvxOpts.Where, platforms, nil)
			if filterErr != nil {
				w.Errorf("%v", filterErr)
				return exitcode.WithCode(filterErr, exitcode.InvalidInput)
			}
			platforms = filtered
			kvxOpts.Where = ""
		}
		res := PluginPackageResult{
			Name:          info.Reference.Name,
			Kind:          string(info.Reference.Kind),
			Version:       info.Reference.Version.String(),
			Reference:     fmt.Sprintf("%s@%s", info.Reference.Name, info.Reference.Version.String()),
			Digest:        info.Digest,
			Catalog:       localCatalog.Path(),
			PlatformCount: len(platforms),
			Platforms:     platforms,
		}
		if writeErr := cmdutil.WriteKvxResult(kvxOpts, res); writeErr != nil {
			w.Errorf("%v", writeErr)
			return exitcode.WithCode(writeErr, exitcode.GeneralError)
		}
		return nil
	}

	w.Successf("Built %s@%s (%d platform(s))", info.Reference.Name, info.Reference.Version.String(), len(platformBinaries))
	w.Sublinef("Digest: %s", info.Digest)
	w.Sublinef("Catalog: %s", localCatalog.Path())
	for _, pb := range platformBinaries {
		w.Sublinef("Platform: %s (%s)", pb.Platform, format.Bytes(int64(len(pb.Data))))
	}

	return nil
}

// parsePlatformFlags parses --platform flags of the form "os/arch=path" into a
// map[platform]path. Checks for duplicates and format correctness.
// Platform validation and path resolution are handled by catalog.ReadPlatformBinaries.
func parsePlatformFlags(flags []string) (map[string]string, error) {
	result := make(map[string]string, len(flags))

	for _, flag := range flags {
		parts := strings.SplitN(flag, "=", 2)
		if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
			return nil, fmt.Errorf("invalid --platform format %q: expected os/arch=path (e.g., linux/amd64=./bin/my-plugin)", flag)
		}

		platform := parts[0]
		path := parts[1]

		if _, exists := result[platform]; exists {
			return nil, fmt.Errorf("duplicate platform %q", platform)
		}

		result[platform] = path
	}

	return result, nil
}
