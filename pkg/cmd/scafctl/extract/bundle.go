// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package extract

import (
	"context"
	_ "embed"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// Options holds options for the extract bundle command.
type Options struct {
	BinaryName  string
	ArtifactRef string
	OutputDir   string
	Resolvers   []string
	Actions     []string
	Include     []string
	ListOnly    bool
	Flatten     bool
	CliParams   *settings.Run
	IOStreams   *terminal.IOStreams
	flags.KvxOutputFlags
}

//go:embed bundle_files_schema.json
var bundleFilesSchemaJSON []byte

// BundleOutput represents the structured output of an extract bundle operation.
type BundleOutput struct {
	Artifact  string                    `json:"artifact"  yaml:"artifact"  doc:"Source solution artifact reference" maxLength:"512" example:"my-solution@1.0.0"`
	OutputDir string                    `json:"outputDir" yaml:"outputDir" doc:"Destination directory for extracted files" maxLength:"1024" example:"./extracted"`
	Files     []bundler.BundleFileEntry `json:"files"     yaml:"files"     doc:"Extracted bundle file entries" maxItems:"10000"`
	TotalSize int64                     `json:"totalSize" yaml:"totalSize" doc:"Total size of extracted files in bytes" maximum:"1099511627776" example:"4096"`
}

// CommandExtractBundle creates the `extract bundle` subcommand.
func CommandExtractBundle(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &Options{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	cmd := &cobra.Command{
		Use:          subBundle + " <artifact-ref>",
		Short:        "Extract files from a bundled solution artifact",
		SilenceUsage: true,
		Long: strings.ReplaceAll(heredoc.Doc(`
			Extract files from a bundled solution artifact, optionally filtering
			by resolver, action, or glob patterns.

			Without filters, extracts all bundled files. With --resolver or
			--action, performs static analysis to determine which files are
			referenced by the specified component(s).

			Examples:
			  # Extract all files to current directory
			  scafctl extract bundle my-solution@1.0.0

			  # Extract to a specific directory
			  scafctl extract bundle my-solution@1.0.0 --output-dir ./extracted

			  # Extract only files needed by a resolver
			  scafctl extract bundle my-solution@1.0.0 --resolver mainTfTemplate

			  # List files without extracting
			  scafctl extract bundle my-solution@1.0.0 --list-only

			  # Extract files matching a glob pattern
			  scafctl extract bundle my-solution@1.0.0 --include "templates/*.tmpl"

			  # Flatten directory structure
			  scafctl extract bundle my-solution@1.0.0 --flatten
		`), settings.CliBinaryName, cliParams.BinaryName),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.ArtifactRef = args[0]
			opts.BinaryName = cliParams.BinaryName
			opts.AppName = cliParams.BinaryName
			return runExtract(cmd.Context(), opts)
		},
	}

	cmd.Flags().StringVar(&opts.OutputDir, "output-dir", ".", "Directory to extract files into")
	cmd.Flags().StringSliceVar(&opts.Resolvers, "resolver", nil, "Extract only files needed by this resolver (repeatable)")
	cmd.Flags().StringSliceVar(&opts.Actions, "action", nil, "Extract only files needed by this action (repeatable)")
	cmd.Flags().StringSliceVar(&opts.Include, "include", nil, "Additional glob patterns to extract (repeatable)")
	cmd.Flags().BoolVar(&opts.ListOnly, "list-only", false, "List files that would be extracted without extracting")
	cmd.Flags().BoolVar(&opts.Flatten, "flatten", false, "Extract all files to a flat directory (no subdirectories)")
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

func runExtract(ctx context.Context, opts *Options) error {
	if opts.BinaryName == "" {
		opts.BinaryName = settings.CliBinaryName
	}

	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	useKvx := flags.ShouldUseKvx(&opts.KvxOutputFlags)
	buildKvxOpts := func(listSchema bool) *kvx.OutputOptions {
		streams := opts.IOStreams
		if streams == nil && w != nil {
			streams = w.IOStreams()
		}
		noColor := opts.CliParams != nil && opts.CliParams.NoColor
		kvxOptions := []kvx.OutputOption{
			kvx.WithIOStreams(streams),
			kvx.WithOutputContext(ctx),
			kvx.WithOutputNoColor(noColor),
			kvx.WithOutputAppName(opts.BinaryName + " extract bundle"),
			kvx.WithOutputColumnOrder([]string{"path", "size"}),
			kvx.WithOutputColumnHints(map[string]tui.ColumnHint{
				"path":   {MaxWidth: 52, Priority: 10, Flex: true},
				"size":   {MaxWidth: 14, Priority: 8},
				"digest": {Hidden: true},
				"layer":  {Hidden: true},
			}),
		}
		if listSchema {
			kvxOptions = append(kvxOptions, kvx.WithOutputDisplaySchemaJSON(bundleFilesSchemaJSON))
		}
		return flags.ToKvxOutputOptions(&opts.KvxOutputFlags, kvxOptions...)
	}

	if useKvx {
		if err := flags.ValidateMutatingOutputOptions(buildKvxOpts(opts.ListOnly)); err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	localCatalog, err := catalog.NewLocalCatalog(*lgr)
	if err != nil {
		w.Errorf("failed to open catalog: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	ref, err := catalog.ParseReference(catalog.ArtifactKindSolution, opts.ArtifactRef)
	if err != nil {
		w.Errorf("invalid artifact reference: %v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	content, bundleData, _, err := localCatalog.FetchWithBundle(ctx, ref)
	if err != nil {
		w.Errorf("failed to fetch artifact: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	var sol solution.Solution
	if err := sol.LoadFromBytes(content); err != nil {
		w.Errorf("failed to parse solution: %v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if len(bundleData) == 0 {
		w.Warningf("artifact has no bundle layer")
		if useKvx {
			if opts.ListOnly {
				return buildKvxOpts(true).Write([]bundler.BundleFileEntry{})
			}
			return buildKvxOpts(false).Write(BundleOutput{
				Artifact:  opts.ArtifactRef,
				OutputDir: opts.OutputDir,
				Files:     []bundler.BundleFileEntry{},
				TotalSize: 0,
			})
		}
		return nil
	}

	// Extract to temp dir first
	tmpDir, err := os.MkdirTemp("", opts.BinaryName+"-extract-*")
	if err != nil {
		return fmt.Errorf("creating temp dir: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	manifest, err := bundler.ExtractBundleTar(bundleData, tmpDir)
	if err != nil {
		w.Errorf("failed to extract bundle: %v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	// Determine which files to extract
	var filesToExtract []bundler.BundleFileEntry
	hasFilter := len(opts.Resolvers) > 0 || len(opts.Actions) > 0 || len(opts.Include) > 0

	if !hasFilter {
		// Extract all files
		filesToExtract = manifest.Files
	} else {
		// Build filtered file set
		needed := make(map[string]bool)

		// Trace resolver file dependencies
		for _, resolverName := range opts.Resolvers {
			_, exists := sol.Spec.Resolvers[resolverName]
			if !exists {
				w.Warningf("resolver %q not found in solution", resolverName)
				continue
			}
			traced := bundler.TraceResolverDeps(resolverName, &sol, make(map[string]bool))
			for _, f := range traced {
				needed[f] = true
			}
		}

		// Trace action file dependencies
		if sol.Spec.Workflow != nil {
			for _, actionName := range opts.Actions {
				a, exists := sol.Spec.Workflow.Actions[actionName]
				if !exists {
					if a2, exists2 := sol.Spec.Workflow.Finally[actionName]; exists2 {
						a = a2
					} else {
						w.Warningf("action %q not found in solution", actionName)
						continue
					}
				}
				traced := bundler.ExtractActionFiles(a)
				for _, f := range traced {
					needed[f] = true
				}
			}
		}

		// Add include globs
		for _, pattern := range opts.Include {
			for _, entry := range manifest.Files {
				if bundler.MatchGlob(pattern, entry.Path) {
					needed[entry.Path] = true
				}
			}
		}

		// Filter manifest files
		for _, entry := range manifest.Files {
			if needed[entry.Path] {
				filesToExtract = append(filesToExtract, entry)
			}
		}
	}

	if opts.ListOnly {
		if useKvx {
			if filesToExtract == nil {
				filesToExtract = []bundler.BundleFileEntry{}
			}
			return buildKvxOpts(true).Write(filesToExtract)
		}
		printFileList(w, filesToExtract, opts.Resolvers, opts.Actions)
		return nil
	}

	// Create output dir
	outDir := opts.OutputDir
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return fmt.Errorf("creating output directory: %w", err)
	}

	// Copy files from temp extraction to output
	var totalSize int64
	extracted := make([]bundler.BundleFileEntry, 0, len(filesToExtract))
	for _, entry := range filesToExtract {
		srcPath := filepath.Join(tmpDir, entry.Path)

		var destPath string
		if opts.Flatten {
			destPath = filepath.Join(outDir, filepath.Base(entry.Path))
		} else {
			destPath = filepath.Join(outDir, entry.Path)
		}

		if err := bundler.CopyFile(srcPath, destPath); err != nil {
			w.Warningf("failed to extract %s: %v", entry.Path, err)
			continue
		}
		extracted = append(extracted, entry)
		totalSize += entry.Size
	}

	if useKvx {
		return buildKvxOpts(false).Write(BundleOutput{
			Artifact:  opts.ArtifactRef,
			OutputDir: outDir,
			Files:     extracted,
			TotalSize: totalSize,
		})
	}

	w.Successf("Extracted %d file(s) (%s) to %s", len(extracted), bundler.FormatSize(totalSize), outDir)
	return nil
}

func printFileList(w *writer.Writer, files []bundler.BundleFileEntry, resolvers, actions []string) {
	if len(resolvers) > 0 {
		w.Infof("Files needed for resolver(s): %s", strings.Join(resolvers, ", "))
	}
	if len(actions) > 0 {
		w.Infof("Files needed for action(s): %s", strings.Join(actions, ", "))
	}

	var totalSize int64
	for _, f := range files {
		w.Plain(fmt.Sprintf("  %-40s (%s)", f.Path, bundler.FormatSize(f.Size)))
		totalSize += f.Size
	}

	w.Plain("")
	w.Infof("Total: %d file(s), %s", len(files), bundler.FormatSize(totalSize))
}
