// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package vendor

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution/builder"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed lock_schema.json
var lockSchemaJSON []byte

func lockColumnHints() map[string]tui.ColumnHint {
	return map[string]tui.ColumnHint{
		"updateCount":   {DisplayName: "Updates"},
		"dryRun":        {DisplayName: "Dry Run"},
		"ref":           {DisplayName: "Ref"},
		"name":          {DisplayName: "Name"},
		"kind":          {DisplayName: "Kind"},
		"status":        {DisplayName: "Status", Format: "status"},
		"lockedVersion": {DisplayName: "Locked"},
		"latestVersion": {DisplayName: "Latest"},
		"constraint":    {DisplayName: "Constraint"},
		"resolvedFrom":  {DisplayName: "Source"},
	}
}

// ValidVendorUpdateOutputTypes lists the output formats accepted by -o/--output.
var ValidVendorUpdateOutputTypes = kvx.BaseOutputFormats()

// UpdateOptions holds options for the vendor update command.
type UpdateOptions struct {
	BinaryName   string
	SolutionPath string
	Dependencies []string
	DryRun       bool
	LockOnly     bool
	PreRelease   bool
	CliParams    *settings.Run
	IOStreams    *terminal.IOStreams
	flags.KvxOutputFlags
}

type vendorUpdateDeps struct {
	solutionFetcher bundler.CatalogFetcher
	buildPluginOpts func(ctx context.Context, w *writer.Writer) (bundler.VendorAllPluginsOptions, error)
}

func resolveBinaryName(ctx context.Context, cliParams *settings.Run, explicit string) string {
	if explicit != "" {
		return explicit
	}
	if cliParams != nil && cliParams.BinaryName != "" {
		return cliParams.BinaryName
	}
	if fromCtx := settings.BinaryNameFromContext(ctx); fromCtx != "" {
		return fromCtx
	}
	return settings.CliBinaryName
}

// CommandUpdate creates the vendor update subcommand.
func CommandUpdate(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	helpBinName := resolveBinaryName(context.Background(), cliParams, "")
	opts := &UpdateOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: helpBinName + " lock update"},
	}

	cmd := &cobra.Command{
		Use:          "update",
		Short:        "Update vendored dependencies and locked plugins",
		SilenceUsage: true,
		Long: cmdutil.ReplaceBinaryName(heredoc.Doc(`
			Re-resolve and update vendored dependencies and locked plugins without a full rebuild.

			Parses the solution YAML (composing partial files when compose is configured)
			and solution.lock, re-resolves sub-solution catalog references and bundle.plugins
			entries against the live catalog chain (respecting version constraints),
			fetches updated sub-solution files into .scafctl/vendor/, and updates solution.lock.

			Use --dependency to update a specific sub-solution or plugin only.
			Use --dry-run to preview what would be updated without writing files.
			Use --lock-only to update solution.lock without writing vendored files.
			Use -o json or -o yaml to emit a machine-readable report on stdout.

			Examples:
			  # Update all vendored dependencies and plugins (auto-discover solution)
			  scafctl lock update

			  # Update from a specific solution file
			  scafctl lock update -f ./my-solution.yaml

			  # Preview updates without making changes
			  scafctl lock update --dry-run

			  # Update only a specific sub-solution or plugin
			  scafctl lock update --dependency deploy-to-k8s
			  scafctl lock update --dependency provider/exec

			  # Update lock file only (don't re-vendor files)
			  scafctl lock update --lock-only

			  # Emit a machine-readable update report on stdout
			  scafctl lock update --dry-run -o json
		`), helpBinName),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			opts.FormatExplicit = cmd.Flags().Changed("output")
			opts.AppName = resolveBinaryName(cmd.Context(), cliParams, opts.BinaryName) + " lock update"
			return runVendorUpdate(cmd.Context(), opts)
		},
	}

	cmd.Flags().StringVarP(&opts.SolutionPath, "file", "f", "", "Path to the solution file (auto-discovered if not provided)")
	cmd.Flags().StringSliceVar(&opts.Dependencies, "dependency", nil, "Update only this dependency or plugin (repeatable)")
	cmd.Flags().BoolVar(&opts.DryRun, "dry-run", false, "Show what would be updated without making changes")
	cmd.Flags().BoolVar(&opts.LockOnly, "lock-only", false, "Update lock file without re-vendoring files")
	cmd.Flags().BoolVar(&opts.PreRelease, "pre-release", false, "Include pre-release versions when resolving")
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

func (o *UpdateOptions) kvxOptions(ctx context.Context, w *writer.Writer) *kvx.OutputOptions {
	var ioStreams *terminal.IOStreams
	if w != nil {
		ioStreams = w.IOStreams()
	}
	if ioStreams == nil {
		ioStreams = o.IOStreams
	}
	if ioStreams == nil {
		ioStreams = terminal.NewIOStreams(os.Stdin, os.Stdout, os.Stderr, false)
	}
	appName := o.AppName
	if appName == "" {
		appName = resolveBinaryName(ctx, o.CliParams, o.BinaryName) + " lock update"
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	return flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(ioStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
	)
}

func vendorWriter(ctx context.Context, opts *UpdateOptions) (context.Context, *writer.Writer) {
	w := writer.FromContext(ctx)
	if w == nil {
		ioStreams := opts.IOStreams
		if ioStreams == nil {
			ioStreams = terminal.NewIOStreams(os.Stdin, os.Stdout, os.Stderr, false)
		}
		cliParams := opts.CliParams
		if cliParams == nil {
			cliParams = settings.NewCliParams()
		}
		w = writer.New(ioStreams, cliParams)
	}
	kvxOpts := opts.kvxOptions(ctx, w)
	if kvx.IsQuietFormat(kvxOpts.Format) {
		w = w.Clone(writer.WithQuiet(), writer.WithHumanToStderr())
	} else if flags.ShouldUseKvx(&opts.KvxOutputFlags) {
		w = w.Clone(writer.WithHumanToStderr())
	}
	return writer.WithWriter(ctx, w), w
}

func runVendorUpdate(ctx context.Context, opts *UpdateOptions) error {
	ctx, w := vendorWriter(ctx, opts)
	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if opts.PreRelease {
		ctx = catalog.WithIncludePreRelease(ctx)
	}

	lgr := logger.FromContext(ctx)
	localCatalog, err := catalog.NewLocalCatalog(*lgr)
	if err != nil {
		w.Errorf("failed to open catalog: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	appCfg := config.FromContext(ctx)
	authReg := auth.RegistryFromContext(ctx)

	solChain, err := catalog.BuildCatalogChain(
		appCfg,
		authReg,
		*lgr,
		catalog.WithChainContext(ctx),
		catalog.WithLocalCatalog(localCatalog),
		catalog.WithoutRemoteCache(),
	)
	if err != nil {
		w.Errorf("failed to build catalog chain: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	var cacheCat *catalog.LocalCatalog
	if !opts.DryRun {
		cacheCat = localCatalog
	}
	deps := vendorUpdateDeps{
		solutionFetcher: &bundler.CatalogChainAdapter{
			Catalog:      solChain,
			LocalCatalog: cacheCat,
		},
		buildPluginOpts: func(pctx context.Context, pw *writer.Writer) (bundler.VendorAllPluginsOptions, error) {
			chainOpts := []catalog.ChainCatalogOption{
				catalog.WithChainContext(pctx),
				catalog.WithLocalCatalog(localCatalog),
				catalog.WithoutRemoteCache(),
			}
			if pw != nil {
				chainOpts = append(chainOpts, catalog.WithPluginWarningHandler(func(msg string) {
					pw.WarnStderrf("%s", msg)
				}))
			}
			pluginFetcher, pfErr := catalog.BuildPluginFetcher(appCfg, authReg, *lgr, chainOpts...)
			if pfErr != nil {
				return bundler.VendorAllPluginsOptions{}, fmt.Errorf("building plugin catalog chain: %w", pfErr)
			}
			verifySig, sigErr := builder.BuildLockSignatureVerifier(pctx, *lgr)
			if sigErr != nil {
				return bundler.VendorAllPluginsOptions{}, sigErr
			}
			return bundler.VendorAllPluginsOptions{
				CatalogResolver: catalogindex.FromCatalogs(pluginFetcher.Catalogs()),
				PluginFetcher:   pluginFetcher,
				Platform:        runtime.GOOS + "/" + runtime.GOARCH,
				VerifySignature: verifySig,
			}, nil
		},
	}

	return runVendorUpdateWithDeps(ctx, opts, deps)
}

func runVendorUpdateWithFetcher(ctx context.Context, opts *UpdateOptions, fetcher bundler.CatalogFetcher) error {
	return runVendorUpdateWithDeps(ctx, opts, vendorUpdateDeps{solutionFetcher: fetcher})
}

func runVendorUpdateWithDeps(ctx context.Context, opts *UpdateOptions, deps vendorUpdateDeps) error {
	binName := resolveBinaryName(ctx, opts.CliParams, opts.BinaryName)
	ctx, w := vendorWriter(ctx, opts)

	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if opts.PreRelease {
		ctx = catalog.WithIncludePreRelease(ctx)
	}

	lgr := logger.FromContext(ctx)
	solutionPath := opts.SolutionPath
	if solutionPath == "" {
		disc, discErr := load.DiscoverFirst(ctx, load.DiscoveryRiskLow, load.WithDiscoveryMode(settings.DiscoveryModeResolver))
		if discErr != nil {
			w.Errorf("%v", discErr)
			return exitcode.WithCode(discErr, prepare.ErrorExitCode(discErr))
		}
		load.ReportDiscoveryNotice(ctx, &disc)
		solutionPath = disc.Path
	}
	absPath, err := provider.AbsFromContext(ctx, solutionPath)
	if err != nil {
		w.Errorf("failed to resolve path: %v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	composedSol, bundleRoot, err := bundler.LoadComposedSolution(absPath)
	if err != nil {
		if errors.Is(err, bundler.ErrSolutionRead) {
			w.Errorf("failed to read solution file %s: %v", solutionPath, err)
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	lockPath := filepath.Join(bundleRoot, bundler.DefaultLockFileName)
	existingLock, err := bundler.LoadLockFile(lockPath)
	if err != nil {
		w.Errorf("failed to load lock file: %v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if existingLock == nil {
		w.Errorf("no lock file found at %s; run '%s package solution' first", lockPath, binName)
		return exitcode.Errorf("no lock file")
	}
	lgr.V(1).Info("loaded lock file", "path", lockPath, "deps", len(existingLock.Dependencies), "plugins", len(existingLock.Plugins))

	var pluginOpts *bundler.VendorAllPluginsOptions
	if deps.buildPluginOpts != nil && bundler.HasPluginDependencies(ctx, composedSol, existingLock) {
		builtOpts, pErr := deps.buildPluginOpts(ctx, w)
		if pErr != nil {
			w.Errorf("failed to check plugin updates: %v", pErr)
			return exitcode.WithCode(pErr, exitcode.CatalogError)
		}
		pluginOpts = &builtOpts
	}

	result, err := bundler.UpdateVendoredDependencies(ctx, composedSol, existingLock, bundler.VendorUpdateRunOptions{
		BundleRoot:      bundleRoot,
		LockPath:        lockPath,
		Dependencies:    opts.Dependencies,
		DryRun:          opts.DryRun,
		LockOnly:        opts.LockOnly,
		SolutionFetcher: deps.solutionFetcher,
		PluginOptions:   pluginOpts,
	})
	if err != nil {
		if errors.Is(err, bundler.ErrInvalidUpdateTarget) {
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		w.Errorf("failed to update dependencies: %v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	renderVendorUpdateProgress(opts, solutionPath, w, result)
	return emitVendorUpdateReport(ctx, opts, w, *result)
}

func renderVendorUpdateProgress(opts *UpdateOptions, solutionPath string, w *writer.Writer, result *bundler.VendorUpdateResult) {
	w.Plainln("")
	if opts.DryRun {
		w.Plainlnf("Checking vendored dependencies for %s...", solutionPath)
	} else {
		w.Plainln("Updating vendored dependencies...")
	}
	w.Plainln("")

	for _, entry := range result.Entries {
		switch entry.Status {
		case bundler.UpdateStatusPruned:
			if opts.DryRun {
				w.Plainlnf("  %s: locked %s (would prune)", entry.Ref, displayLockedVersion(entry.LockedVersion))
			} else {
				w.Successf("  %s: pruned (%s)", entry.Ref, displayLockedVersion(entry.LockedVersion))
			}
		case bundler.UpdateStatusAdded, bundler.UpdateStatusUpdated:
			if opts.DryRun {
				w.Plainlnf("  %s:", entry.Ref)
				w.Plainlnf("    locked:   %s (%s)", displayLockedVersion(entry.LockedVersion), displayLockedDigest(entry.LockedDigest))
				w.Plainlnf("    latest:   %s (%s)", entry.LatestVersion, bundler.TruncateDigest(entry.LatestDigest))
				w.Plainln("    action:   would update")
			} else {
				w.Successf("  %s: %s -> %s (%s -> %s)", entry.Ref, displayLockedVersion(entry.LockedVersion), entry.LatestVersion, displayLockedDigest(entry.LockedDigest), bundler.TruncateDigest(entry.LatestDigest))
			}
		default:
			w.Plainlnf("  - %s: up to date (%s)", entry.Ref, entry.LatestVersion)
		}
	}

	for _, pe := range result.PluginEntries {
		switch pe.Status {
		case bundler.UpdateStatusPruned:
			if opts.DryRun {
				w.Plainlnf("  %s (%s): locked %s (would prune)", pe.DisplayName(), pe.Kind, displayLockedVersion(pe.LockedVersion))
			} else {
				w.Successf("  %s (%s): pruned (%s)", pe.DisplayName(), pe.Kind, displayLockedVersion(pe.LockedVersion))
			}
		case bundler.UpdateStatusAdded, bundler.UpdateStatusUpdated:
			if opts.DryRun {
				w.Plainlnf("  %s (%s):", pe.DisplayName(), pe.Kind)
				w.Plainlnf("    locked:   %s (%s)", displayLockedVersion(pe.LockedVersion), displayLockedDigest(pe.LockedDigest))
				w.Plainlnf("    latest:   %s (%s)", pe.LatestVersion, bundler.TruncateDigest(pe.LatestDigest))
				w.Plainln("    action:   would update")
			} else {
				w.Successf("  %s (%s): %s -> %s (%s -> %s)", pe.DisplayName(), pe.Kind, displayLockedVersion(pe.LockedVersion), pe.LatestVersion, displayLockedDigest(pe.LockedDigest), bundler.TruncateDigest(pe.LatestDigest))
			}
		default:
			w.Plainlnf("  - %s (%s): %s up to date (%s)", pe.DisplayName(), pe.Kind, pe.LatestVersion, bundler.TruncateDigest(pe.LatestDigest))
		}
	}

	if len(result.PluginEntries) == 0 {
		for _, msg := range result.PluginMessages {
			w.Plainln(msg)
		}
	}
	w.Plainln("")

	switch {
	case opts.DryRun && result.UpdateCount > 0:
		w.Plainlnf("Summary: %d dependency(ies) would be updated", result.UpdateCount)
	case opts.DryRun:
		w.Plainln("All dependencies are up to date")
	case result.UpdateCount == 0:
		w.Plainln("All dependencies are up to date")
	default:
		w.Successf("Updated %s", bundler.DefaultLockFileName)
	}
}

func emitVendorUpdateReport(ctx context.Context, opts *UpdateOptions, w *writer.Writer, result bundler.VendorUpdateResult) error {
	if !flags.ShouldUseKvx(&opts.KvxOutputFlags) {
		return nil
	}
	kvxOpts := opts.kvxOptions(ctx, w)
	hadWhere := kvxOpts.Where != ""
	if hadWhere {
		filtered, err := kvx.FilterSliceWhere(kvxOpts.Where, result.Entries, nil)
		if err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		result.Entries = filtered
		kvxOpts.Where = ""
	}
	var payload any = result
	useCard := kvx.IsAutoFormat(kvxOpts.Format) &&
		!kvxOpts.Interactive &&
		kvxOpts.Expression == "" &&
		!hadWhere
	if useCard {
		kvxOpts.DisplaySchemaJSON = lockSchemaJSON
		kvxOpts.ColumnHints = lockColumnHints()
		payload = buildLockCardPayload(result)
	}
	if err := cmdutil.WriteKvxResult(kvxOpts, payload); err != nil {
		if w != nil {
			w.Errorf("failed to write output: %v", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	return nil
}

// buildLockCardPayload projects VendorUpdateResult into a display-focused map
// for the x-kvx-detail card so nested dependency/plugin tables show concise
// version and status columns without raw 64-char SHA digests.
func buildLockCardPayload(result bundler.VendorUpdateResult) map[string]any {
	doc := map[string]any{
		"updateCount": result.UpdateCount,
		"dryRun":      result.DryRun,
	}
	if len(result.Entries) > 0 {
		entries := make([]map[string]any, 0, len(result.Entries))
		for _, e := range result.Entries {
			entries = append(entries, map[string]any{
				"ref":           e.Ref,
				"status":        e.Status,
				"lockedVersion": displayLockedVersion(e.LockedVersion),
				"latestVersion": e.LatestVersion,
				"constraint":    e.Constraint,
			})
		}
		doc["entries"] = entries
	}
	if len(result.PluginEntries) > 0 {
		plugins := make([]map[string]any, 0, len(result.PluginEntries))
		for _, p := range result.PluginEntries {
			plugins = append(plugins, map[string]any{
				"name":          p.DisplayName(),
				"kind":          p.Kind,
				"status":        p.Status,
				"lockedVersion": displayLockedVersion(p.LockedVersion),
				"latestVersion": p.LatestVersion,
				"resolvedFrom":  p.ResolvedFrom,
			})
		}
		doc["pluginEntries"] = plugins
	}
	if len(result.Messages) > 0 {
		doc["messages"] = result.Messages
	}
	if len(result.PluginMessages) > 0 {
		doc["pluginMessages"] = result.PluginMessages
	}
	return doc
}

func displayLockedVersion(v string) string {
	if v == "" {
		return "(unlocked)"
	}
	return v
}

func displayLockedDigest(d string) string {
	if d == "" {
		return "none"
	}
	return bundler.TruncateDigest(d)
}
