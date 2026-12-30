// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package diff

import (
	"context"
	"fmt"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/soldiff"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// BundleDiffOptions holds options for the diff bundle command.
type BundleDiffOptions struct {
	RefA         string
	RefB         string
	FilesOnly    bool
	SolutionOnly bool
	Ignore       []string
	CliParams    *settings.Run
	IOStreams    *terminal.IOStreams

	flags.KvxOutputFlags
}

// CommandDiffBundle creates the `diff bundle` subcommand.
func CommandDiffBundle(cliParams *settings.Run, ioStreams *terminal.IOStreams, binaryName string) *cobra.Command {
	opts := &BundleDiffOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}
	opts.AppName = cliParams.BinaryName

	cmd := &cobra.Command{
		Use:          subBundle + " <ref-a> <ref-b>",
		Short:        "Show changes between two bundled solution versions",
		SilenceUsage: true,
		Long: heredoc.Docf(`
			Show what changed between two versions of a bundled artifact,
			enabling informed upgrade decisions and change auditing.

			Compares:
			  - Solution YAML (metadata, resolvers, calls, functions, actions, outputs, testing)
			  - Bundled files (UTF-8 file previews, binary size summaries, added/removed/modified)
			  - Vendored dependencies (added/removed/upgraded versions)
			  - Plugin dependencies (version or kind changed)

			Examples:
			  # Compare two versions
			  %[1]s diff bundle my-solution@1.0.0 my-solution@2.0.0

			  # Interactive side-by-side diff TUI
			  %[1]s diff bundle my-solution@1.0.0 my-solution@2.0.0 -i

			  # Show only file changes
			  %[1]s diff bundle my-solution@1.0.0 my-solution@2.0.0 --files-only

			  # Show only solution structure changes
			  %[1]s diff bundle my-solution@1.0.0 my-solution@2.0.0 --solution-only

			  # JSON output for scripting
			  %[1]s diff bundle my-solution@1.0.0 my-solution@2.0.0 -o json
		`, binaryName),
		Args: cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.RefA = args[0]
			opts.RefB = args[1]
			return runBundleDiff(cmd.Context(), opts)
		},
	}

	cmd.Flags().BoolVar(&opts.FilesOnly, "files-only", false, "Show only file changes, skip solution YAML diff")
	cmd.Flags().BoolVar(&opts.SolutionOnly, "solution-only", false, "Show only solution YAML diff, skip file changes")
	cmd.Flags().StringSliceVar(&opts.Ignore, "ignore", nil, "Glob patterns to exclude from diff (repeatable)")
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

// bundleDiffResult aliases the domain diff result for brevity.
type bundleDiffResult = bundler.DiffResult

func runBundleDiff(ctx context.Context, opts *BundleDiffOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	localCatalog, err := catalog.NewLocalCatalog(*lgr)
	if err != nil {
		w.Errorf("failed to open catalog: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	// Fetch both artifacts
	solA, manifestA, err := bundler.FetchAndExtract(ctx, localCatalog, opts.RefA)
	if err != nil {
		w.Errorf("failed to fetch %s: %v", opts.RefA, err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}
	defer solA.Cleanup()

	solB, manifestB, err := bundler.FetchAndExtract(ctx, localCatalog, opts.RefB)
	if err != nil {
		w.Errorf("failed to fetch %s: %v", opts.RefB, err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}
	defer solB.Cleanup()

	result := &bundleDiffResult{
		RefA: opts.RefA,
		RefB: opts.RefB,
	}

	// Solution YAML diff
	if !opts.FilesOnly {
		solDiff := soldiff.Compare(solA.Sol, solB.Sol)
		structDiff := bundler.DiffSolutions(solA.Sol, solB.Sol)
		if structDiff != nil || (solDiff != nil && len(solDiff.Changes) > 0) {
			if structDiff == nil {
				structDiff = &bundler.SolutionDiff{}
			}
			if solDiff != nil && len(solDiff.Changes) > 0 {
				structDiff.Changes = make([]bundler.SolutionFieldChange, 0, len(solDiff.Changes))
				for _, c := range solDiff.Changes {
					structDiff.Changes = append(structDiff.Changes, bundler.SolutionFieldChange{
						Field:    c.Field,
						Type:     c.Type,
						OldValue: c.OldValue,
						NewValue: c.NewValue,
					})
				}
			}
			result.Solution = structDiff
		}
	}

	// Files diff
	if !opts.SolutionOnly {
		result.Files = bundler.DiffFiles(manifestA, manifestB, opts.Ignore)
		bundler.PopulateFilesDiffContent(result.Files, solA.TmpDir, solB.TmpDir)
		result.Vendored = bundler.DiffVendored(manifestA, manifestB)
	}

	// Plugin diff
	if !opts.FilesOnly {
		result.Plugins = bundler.DiffPlugins(manifestA, manifestB)
	}

	// Output
	appName := opts.CliParams.BinaryName + " diff bundle"
	return writeDiffOutput(ctx, w, opts.IOStreams, &opts.KvxOutputFlags, appName, result, reportFromBundleDiff(result))
}

// reportFromBundleDiff maps a bundler.DiffResult into the shared diff report.
func reportFromBundleDiff(result *bundler.DiffResult) *kvx.DiffReport {
	r := kvx.NewDiffReport("bundle", result.RefA, result.RefB)

	if result.Solution != nil {
		if len(result.Solution.Changes) > 0 {
			for _, c := range result.Solution.Changes {
				r.Add(kvx.DiffEntry{
					Group:  "solution",
					Path:   c.Field,
					Kind:   changeKindFromString(c.Type),
					Before: c.OldValue,
					After:  c.NewValue,
				})
			}
		} else {
			addBundleDiffSets(r, "resolvers", result.Solution.Resolvers)
			addBundleDiffSets(r, "actions", result.Solution.Actions)
		}
	}
	if result.Files != nil {
		for _, f := range result.Files.Added {
			r.Add(kvx.DiffEntry{
				Group:  "files",
				Path:   f.Path,
				Kind:   kvx.DiffChangeAdded,
				After:  f.After,
				Detail: fileSizeDetail(f.Size),
			})
		}
		for _, f := range result.Files.Modified {
			r.Add(kvx.DiffEntry{
				Group:  "files",
				Path:   f.Path,
				Kind:   kvx.DiffChangeModified,
				Before: f.Before,
				After:  f.After,
				Detail: modifiedFileSizeDetail(f),
			})
		}
		for _, f := range result.Files.Removed {
			r.Add(kvx.DiffEntry{
				Group:  "files",
				Path:   f.Path,
				Kind:   kvx.DiffChangeRemoved,
				Before: f.Before,
				Detail: fileSizeDetail(f.Size),
			})
		}
	}
	if result.Vendored != nil {
		for _, v := range result.Vendored.Added {
			r.Add(kvx.DiffEntry{
				Group:  "vendored",
				Path:   v.Name,
				Kind:   kvx.DiffChangeAdded,
				After:  nonEmptyPayload(v.Version),
				Detail: v.Version,
			})
		}
		for _, v := range result.Vendored.Upgraded {
			r.Add(kvx.DiffEntry{
				Group:  "vendored",
				Path:   v.Name,
				Kind:   kvx.DiffChangeModified,
				Before: nonEmptyPayload(v.From),
				After:  nonEmptyPayload(v.To),
				Detail: v.From + " -> " + v.To,
			})
		}
		for _, v := range result.Vendored.Removed {
			r.Add(kvx.DiffEntry{
				Group:  "vendored",
				Path:   v.Name,
				Kind:   kvx.DiffChangeRemoved,
				Before: nonEmptyPayload(v.Version),
				Detail: v.Version,
			})
		}
	}
	if result.Plugins != nil {
		for _, p := range result.Plugins.Added {
			r.Add(kvx.DiffEntry{
				Group:  "plugins",
				Path:   p.Name,
				Kind:   kvx.DiffChangeAdded,
				After:  nonEmptyPayload(p.VersionTo),
				Detail: p.VersionTo,
			})
		}
		for _, p := range result.Plugins.Modified {
			r.Add(kvx.DiffEntry{
				Group:  "plugins",
				Path:   p.Name,
				Kind:   kvx.DiffChangeModified,
				Before: nonEmptyPayload(p.VersionFrom),
				After:  nonEmptyPayload(p.VersionTo),
				Detail: p.VersionFrom + " -> " + p.VersionTo,
			})
		}
		for _, p := range result.Plugins.Removed {
			r.Add(kvx.DiffEntry{
				Group:  "plugins",
				Path:   p.Name,
				Kind:   kvx.DiffChangeRemoved,
				Before: nonEmptyPayload(p.VersionFrom),
				Detail: p.VersionFrom,
			})
		}
	}
	return r
}

func addBundleDiffSets(r *kvx.DiffReport, group string, ds bundler.DiffSets) {
	for _, name := range ds.Added {
		r.Add(kvx.DiffEntry{Group: group, Path: name, Kind: kvx.DiffChangeAdded})
	}
	for _, name := range ds.Modified {
		r.Add(kvx.DiffEntry{Group: group, Path: name, Kind: kvx.DiffChangeModified})
	}
	for _, name := range ds.Removed {
		r.Add(kvx.DiffEntry{Group: group, Path: name, Kind: kvx.DiffChangeRemoved})
	}
}

func fileSizeDetail(size int64) string {
	if size <= 0 {
		return ""
	}
	return bundler.FormatSize(size)
}

func modifiedFileSizeDetail(f bundler.FileDiffEntry) string {
	before, after := f.SizeBefore, f.Size
	if before <= 0 && after <= 0 {
		if f.Before != nil && f.After != nil {
			return "0 B -> 0 B"
		}
		return ""
	}
	if before <= 0 {
		if f.Before != nil {
			return fmt.Sprintf("0 B -> %s", bundler.FormatSize(after))
		}
		return bundler.FormatSize(after)
	}
	if after <= 0 {
		if f.After != nil {
			return fmt.Sprintf("%s -> 0 B", bundler.FormatSize(before))
		}
		return bundler.FormatSize(before)
	}
	return fmt.Sprintf("%s -> %s", bundler.FormatSize(before), bundler.FormatSize(after))
}

func nonEmptyPayload(s string) any {
	if s == "" {
		return "present"
	}
	return s
}
