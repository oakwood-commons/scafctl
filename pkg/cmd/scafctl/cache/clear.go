// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package cache

import (
	"context"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	cachelib "github.com/oakwood-commons/scafctl/pkg/cache"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// ClearOptions holds options for the clear command.
type ClearOptions struct {
	CliParams *settings.Run
	IOStreams *terminal.IOStreams
	Kind      string
	Name      string
	Yes       bool
	flags.KvxOutputFlags

	clearFn func(kind cachelib.Kind, binaryName, pattern string) (cachelib.ClearOutput, error)
}

const (
	// KindAll clears all caches.
	KindAll cachelib.Kind = cachelib.KindAll
	// KindHTTP clears the HTTP response cache.
	KindHTTP cachelib.Kind = cachelib.KindHTTP
	// KindBuild clears the build cache (incremental build fingerprints).
	KindBuild cachelib.Kind = cachelib.KindBuild
	// KindPlugins clears the plugin binary cache.
	KindPlugins cachelib.Kind = cachelib.KindPlugins
	// KindFingerprints clears the action fingerprint cache.
	KindFingerprints cachelib.Kind = cachelib.KindFingerprints
)

// ValidKinds lists all valid cache kinds.
var ValidKinds = cachelib.ValidKinds

// CommandClear creates the clear command.
func CommandClear(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	bin := cliBinaryName(cliParams)
	options := &ClearOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: bin},
	}

	cmd := &cobra.Command{
		Use:          "clear",
		Aliases:      []string{"clean", "rm"},
		Short:        "Clear cached content",
		SilenceUsage: true,
		Long: strings.ReplaceAll(heredoc.Doc(`
			Clear cached content from the scafctl cache.

			By default, clears all cached content. Use --kind to clear a specific
			type of cache, or --name to clear cache entries matching a pattern.

			Cache kinds:
			  all          - Clear all caches (default)
			  http         - Clear HTTP response cache
			  build        - Clear build cache (incremental build fingerprints)
			  plugins      - Clear plugin cache (downloaded provider and auth-handler plugins)
			  fingerprints - Clear action fingerprint cache (up-to-date action hashes)

			Examples:
			  # Clear all caches
			  scafctl cache clear

			  # Clear only HTTP cache
			  scafctl cache clear --kind http

			  # Clear only plugin cache
			  scafctl cache clear --kind plugins

			  # Clear cached plugins matching a pattern
			  scafctl cache clear --kind plugins --name "aws*"

			  # Clear HTTP cache entries matching a pattern
			  scafctl cache clear --kind http --name "api.github.com*"

			  # Skip confirmation prompt
			  scafctl cache clear --yes

			  # Show what was cleared as JSON
			  scafctl cache clear --yes -o json
		`), settings.CliBinaryName, bin),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			noColor := cliParams != nil && cliParams.NoColor
			kvxOpts := flags.ToKvxOutputOptions(&options.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(cmd.Context()),
				kvx.WithOutputNoColor(noColor),
				kvx.WithOutputAppName(bin+" cache clear"),
			)
			return runClear(cmd.Context(), options, kvxOpts)
		},
	}

	flags.AddKvxOutputFlagsToStruct(cmd, &options.KvxOutputFlags)
	cmd.Flags().StringVarP(&options.Kind, "kind", "k", "", fmt.Sprintf("Kind of cache to clear (%s)", strings.Join(ValidKinds, ", ")))
	cmd.Flags().StringVarP(&options.Name, "name", "n", "", "Clear cache entries matching this pattern (supports glob wildcards)")
	cmd.Flags().BoolVarP(&options.Yes, "yes", "y", false, "Skip confirmation prompt")

	return cmd
}

func runClear(ctx context.Context, options *ClearOptions, outputOpts *kvx.OutputOptions) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	kind, err := cachelib.ParseKind(options.Kind)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	useKvx := flags.ShouldUseKvx(&options.KvxOutputFlags) ||
		(outputOpts != nil && (outputOpts.FormatExplicit || outputOpts.Interactive || outputOpts.Expression != "" || outputOpts.Where != "" ||
			(outputOpts.Format != "" && outputOpts.Format != kvx.OutputFormatAuto)))
	if useKvx {
		preflightOpts := outputOpts
		if preflightOpts == nil {
			preflightOpts = flags.ToKvxOutputOptions(&options.KvxOutputFlags, kvx.WithIOStreams(options.IOStreams))
		}
		if err := flags.ValidateMutatingOutputOptions(preflightOpts); err != nil {
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	description := "all cached content"
	if kind != KindAll {
		description = fmt.Sprintf("%s cache", kind)
	}
	if options.Name != "" {
		description += fmt.Sprintf(" matching %q", options.Name)
	}

	quietOutput := outputOpts != nil && kvx.IsQuietFormat(outputOpts.Format)
	if !options.Yes {
		in := input.FromContext(ctx)
		if in == nil {
			return fmt.Errorf("input not initialized in context")
		}
		confirmed, confirmErr := in.Confirm(input.NewConfirmOptions().
			WithPrompt(fmt.Sprintf("Clear %s?", description)).
			WithDefault(false))
		if confirmErr != nil {
			wrappedErr := fmt.Errorf("failed to read confirmation: %w", confirmErr)
			w.Errorf("%v", wrappedErr)
			return exitcode.WithCode(wrappedErr, exitcode.GeneralError)
		}
		if !confirmed {
			w.Info("Cache clear cancelled")
			return nil
		}
	}

	bin := cliBinaryName(options.CliParams)
	clearFn := options.clearFn
	if clearFn == nil {
		clearFn = cachelib.ClearByKind
	}
	output, err := clearFn(kind, bin, options.Name)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	if quietOutput {
		return nil
	}

	for _, s := range output.Skipped {
		if s.Version != "" {
			w.WarnStderrf("Skipped %s@%s (%s): %s", s.Name, s.Version, s.Platform, s.Reason)
		} else {
			w.WarnStderrf("Skipped %s: %s", s.Name, s.Reason)
		}
	}

	if outputOpts != nil && useKvx {
		return outputOpts.Write(output)
	}

	if output.RemovedFiles == 0 {
		if len(output.Skipped) > 0 {
			w.Infof("No cached content removed (%d entry(s) skipped)", len(output.Skipped))
		} else {
			w.Infof("No cached content found")
		}
	} else {
		w.Successf("Cleared cache")
		w.Sublinef("Removed files: %d", output.RemovedFiles)
		w.Sublinef("Reclaimed: %s", output.RemovedHuman)
	}

	return nil
}
