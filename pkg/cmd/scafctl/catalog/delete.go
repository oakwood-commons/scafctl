// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/input"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// DeleteOutput represents the structured output of a single-artifact delete operation.
type DeleteOutput struct {
	Name    string `json:"name" yaml:"name" doc:"Artifact name" maxLength:"255" example:"my-solution"`
	Version string `json:"version,omitempty" yaml:"version,omitempty" doc:"Artifact version or digest" maxLength:"128" example:"1.0.0"`
	Kind    string `json:"kind,omitempty" yaml:"kind,omitempty" doc:"Artifact kind" maxLength:"32" example:"solution"`
	Target  string `json:"target" yaml:"target" doc:"Catalog or remote repository path" maxLength:"1024" example:"local"`
	DryRun  bool   `json:"dryRun,omitempty" yaml:"dryRun,omitempty" doc:"Whether this was a dry run"`
	Deleted bool   `json:"deleted" yaml:"deleted" doc:"Whether the artifact was deleted"`
}

// DeleteAllOutput represents the structured output of a --all delete operation.
type DeleteAllOutput struct {
	Deleted    int      `json:"deleted" yaml:"deleted" doc:"Number of artifacts deleted or matched" maximum:"100000" example:"3"`
	Failed     int      `json:"failed,omitempty" yaml:"failed,omitempty" doc:"Number of failures encountered" maximum:"100000" example:"0"`
	References []string `json:"references" yaml:"references" doc:"Deleted or matched artifact references" maxItems:"100000"`
	DryRun     bool     `json:"dryRun,omitempty" yaml:"dryRun,omitempty" doc:"Whether this was a dry run"`
	Cancelled  bool     `json:"cancelled,omitempty" yaml:"cancelled,omitempty" doc:"Whether confirmation was declined"`
}

// DeleteOptions holds options for the delete command.
type DeleteOptions struct {
	Reference string
	All       bool   // Delete all local artifacts (--all, root command only)
	Yes       bool   // Skip the --all confirmation prompt (--yes/-y, root command only)
	DryRun    bool   // Show what would be deleted without deleting (--dry-run)
	Catalog   string // Target catalog for remote delete (URL or config name, --catalog)
	Kind      string // Artifact kind (--kind/-k or kind subcommand)
	Origin    string // Local artifact origin selector: "built" or a registry URL (--origin)
	Insecure  bool
	CliParams *settings.Run
	IOStreams *terminal.IOStreams
	flags.KvxOutputFlags
}

func (o *DeleteOptions) kvxOptions(ctx context.Context) *kvx.OutputOptions {
	appName := o.AppName
	if appName == "" {
		appName = cliBinaryName(o.CliParams) + " catalog delete"
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	return flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
	)
}

// CommandDelete creates the delete command.
func CommandDelete(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	bin := cliBinaryName(cliParams)
	options := &DeleteOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: bin + " catalog delete"},
	}

	cmd := &cobra.Command{
		Use:          "delete <reference>",
		Aliases:      []string{"rm", "remove"},
		Short:        "Delete an artifact from the local catalog or a remote OCI registry",
		SilenceUsage: true,
		Long: heredoc.Docf(`
			Delete a catalog artifact from the local catalog or from a remote OCI registry.

			Target scope is explicit and predictable:
			  - Local catalog (default for short references):
			      %[1]s catalog delete <name@version> [--kind <kind>]
			    Short references without --catalog NEVER delete from a remote registry.
			  - Remote OCI registry (requires --catalog or a full remote reference):
			      %[1]s catalog delete <name@version> --catalog <remote> [--kind <kind>]
			      %[1]s catalog delete <registry>/<repository>/<kind>/<name>@<version>

			Kind subcommands remain available as convenience forms:
			  - %[1]s catalog delete solution <name@version>
			  - %[1]s catalog delete provider <name@version>
			  - %[1]s catalog delete auth-handler <name@version>

			You must specify the exact version to delete. When --kind (-k) is
			omitted and multiple kinds match <name@version>, deletion fails
			closed without removing anything.

			Use --all to delete all artifacts from the local catalog. --all cannot
			be combined with a reference or --catalog; --yes (-y) skips its
			confirmation prompt.

			Examples:
			  # Delete a short reference from the local catalog
			  %[1]s catalog delete my-solution@1.0.0

			  # Delete a specific kind from the local catalog
			  %[1]s catalog delete github@1.0.0 --kind provider

			  # Delete from a named remote catalog
			  %[1]s catalog delete my-solution@1.0.0 --catalog my-registry

			  # Delete from a remote registry using a full OCI reference
			  %[1]s catalog delete ghcr.io/myorg/%[1]s/solutions/my-solution@1.0.0

			  # Delete all local artifacts
			  %[1]s catalog delete --all

			  # Delete all local artifacts (skip confirmation)
			  %[1]s catalog delete --all --yes
		`, bin),
		Args: cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			options.FormatExplicit = cmd.Flags().Changed("output")
			options.AppName = cliBinaryName(cliParams) + " catalog delete"
			if options.All {
				if len(args) > 0 {
					err := exitcode.WithCode(errors.New("--all cannot be used with positional arguments"), exitcode.InvalidInput)
					reportCmdError(cmd, err)
					return err
				}
				if options.Catalog != "" && !strings.EqualFold(options.Catalog, catalog.LocalCatalogName) {
					err := exitcode.WithCode(errors.New("--all only applies to the local catalog and cannot be used with --catalog"), exitcode.InvalidInput)
					reportCmdError(cmd, err)
					return err
				}
				if options.Origin != "" {
					err := exitcode.WithCode(errors.New("--all cannot be used with --origin"), exitcode.InvalidInput)
					reportCmdError(cmd, err)
					return err
				}
				return runDeleteAll(cmd.Context(), options)
			}
			if len(args) != 1 {
				if err := reportUnknownKind(cmd, "delete", bin, args); err != nil {
					return err
				}
				err := exitcode.WithCode(
					fmt.Errorf("requires exactly 1 argument: %s catalog delete <name@version | full-remote-reference>", bin),
					exitcode.InvalidInput,
				)
				reportCmdError(cmd, err)
				return err
			}
			options.Reference = args[0]
			return runDelete(cmd.Context(), options)
		},
	}

	cmd.Flags().BoolVar(&options.All, "all", false, "Delete all artifacts from the local catalog")
	cmd.Flags().BoolVarP(&options.Yes, "yes", "y", false, "Skip the --all confirmation prompt")
	cmd.Flags().StringVarP(&options.Catalog, "catalog", "c", "", catalogFlagUsage)
	cmd.Flags().StringVarP(&options.Kind, "kind", "k", "", "Artifact kind (solution, provider, auth-handler, or 'plugin')")
	cmd.Flags().StringVar(&options.Origin, "origin", "", `Select the local artifact by origin: "built" or the registry URL it was pulled from (e.g. ghcr.io/org/plugins)`)
	cmd.PersistentFlags().BoolVar(&options.DryRun, "dry-run", false, "Show what would be deleted without actually deleting")
	cmd.PersistentFlags().BoolVar(&options.Insecure, "insecure", false, "Allow insecure HTTP connections")
	flags.AddKvxOutputFlagsToStruct(cmd, &options.KvxOutputFlags)
	addDeleteKindCommands(cmd, cliParams, ioStreams, options)

	return cmd
}

// validateDeleteRoot checks the root delete options for either a full remote
// OCI reference or a short reference (<name@version>). Short references default
// safely to the local catalog unless --catalog is explicitly set.
func validateDeleteRoot(opts *DeleteOptions) error {
	kinds, ok := catalog.ExpandKindSelector(opts.Kind)
	if !ok {
		return &catalog.InvalidReferenceError{
			Input:   opts.Kind,
			Message: fmt.Sprintf("invalid kind %q: must be 'solution', 'provider', 'auth-handler', or 'plugin'", opts.Kind),
		}
	}

	if !looksLikeRemoteReference(opts.Reference) {
		if opts.Reference == "" {
			return errors.New(deleteVersionRequiredMsg)
		}
		if _, version := catalog.ParseNameVersion(opts.Reference); version == "" {
			return errors.New(deleteVersionRequiredMsg)
		}
		if opts.Origin != "" && opts.Catalog != "" && !strings.EqualFold(opts.Catalog, catalog.LocalCatalogName) {
			return ErrOriginWithCatalog
		}
		return nil
	}

	if opts.Catalog != "" {
		return ErrCatalogWithRemoteReference
	}
	if opts.Origin != "" {
		return ErrOriginWithCatalog
	}

	remoteRef, err := catalog.ParseRemoteReference(opts.Reference)
	if err != nil {
		return fmt.Errorf("invalid reference: %w", err)
	}

	if remoteRef.Tag == "" {
		return errors.New("version required: use format 'registry/repo/kind/name@version'")
	}

	if len(kinds) > 0 && remoteRef.Kind != "" && !containsKind(kinds, remoteRef.Kind) {
		return &catalog.InvalidReferenceError{
			Input:   opts.Reference,
			Message: fmt.Sprintf("--kind %q conflicts with artifact kind %q in remote reference", opts.Kind, remoteRef.Kind),
		}
	}

	return nil
}

// buildDeleteRemoteReference derives the delete target from a full remote
// reference. Origin does not apply to remote artifacts, so Source stays unset.
func buildDeleteRemoteReference(ctx context.Context, opts *DeleteOptions) (deleteReferenceBuild, error) {
	w := writer.FromContext(ctx)
	w.Verbose("Deleting from full OCI reference")

	remoteRef, err := catalog.ParseRemoteReference(opts.Reference)
	if err != nil {
		return deleteReferenceBuild{}, fmt.Errorf("invalid remote reference: %w", err)
	}

	ref, err := remoteRef.ToReference()
	if err != nil {
		return deleteReferenceBuild{}, fmt.Errorf("invalid reference: %w", err)
	}
	if ref.Kind == "" {
		if kinds, ok := catalog.ExpandKindSelector(opts.Kind); ok && len(kinds) == 1 {
			ref.Kind = kinds[0]
		}
	}

	verboseRefInfo(w, remoteRef.Name, string(ref.Kind), remoteRef.Tag)

	return deleteReferenceBuild{
		Reference:  ref,
		Registry:   remoteRef.Registry,
		Repository: remoteRef.Repository,
	}, nil
}

// runDelete deletes an artifact on the root delete command:
//   - Full remote OCI reference -> remote registry delete
//   - Short reference with explicit --catalog <remote> -> remote registry delete
//   - Short reference without --catalog (or --catalog local) -> LOCAL catalog ONLY
func runDelete(ctx context.Context, opts *DeleteOptions) error {
	w := writer.FromContext(ctx)

	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if err := validateDeleteRoot(opts); err != nil {
		w.Errorf("validation failed for delete %q: %v", opts.Reference, err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if looksLikeRemoteReference(opts.Reference) {
		built, err := buildDeleteRemoteReference(ctx, opts)
		if err != nil {
			w.Errorf("failed to build delete reference for %q: %v", opts.Reference, err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		return deleteFromRemoteCatalogResolved(ctx, opts, built)
	}

	// Safety guardrail: short references without an explicit non-local --catalog
	// target ONLY the local catalog.
	targetOpts := *opts
	if strings.EqualFold(targetOpts.Catalog, catalog.LocalCatalogName) {
		targetOpts.Catalog = ""
	}

	built, err := newDeleteReferenceBuilder(ctx, &targetOpts).
		parseReference().
		parseOrigin().
		resolveCatalogLocation().
		Build()
	if err != nil {
		w.Errorf("failed to build delete reference for %q: %v", opts.Reference, err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if targetOpts.Catalog != "" {
		return deleteFromRemoteCatalogResolved(ctx, &targetOpts, built)
	}
	return deleteFromLocalCatalog(ctx, &targetOpts, built)
}

func deleteFromRemoteCatalogResolved(ctx context.Context, opts *DeleteOptions, build deleteReferenceBuild) error {
	w := writer.FromContext(ctx)

	remoteCatalog, err := newRemoteCatalog(ctx, opts.Catalog, opts.Insecure, build.Registry, build.Repository)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	if build.Reference.Kind == "" {
		kinds, _ := catalog.ExpandKindSelector(opts.Kind)
		if !looksLikeRemoteReference(opts.Reference) || len(kinds) > 1 {
			info, resolveErr := catalog.ResolveCatalogKinds(ctx, remoteCatalog, build.Reference, effectiveInspectKinds(kinds))
			if resolveErr != nil {
				var ambKind *catalog.AmbiguousKindError
				if errors.As(resolveErr, &ambKind) {
					ambErr := fmt.Errorf("artifact %q matches multiple kinds (%s) in remote catalog; specify --kind",
						opts.Reference, joinKinds(ambKind.Kinds))
					w.Errorf("%v", ambErr)
					return exitcode.WithCode(ambErr, exitcode.InvalidInput)
				}
				if catalog.IsNotFound(resolveErr) {
					w.Errorf("artifact %q not found in remote registry", opts.Reference)
					return exitcode.WithCode(resolveErr, exitcode.FileNotFound)
				}
				w.Errorf("failed to resolve artifact: %v", resolveErr)
				hintOnCatalogAuthError(ctx, w, build.Registry, opts.Catalog, remoteCatalog.AuthHandlerName(), resolveErr)
				return exitcode.WithCode(resolveErr, exitcode.CatalogError)
			}
			build.Reference.Kind = info.Reference.Kind
		}
	}

	return deleteFromRemote(ctx, opts, remoteCatalog, build, build.Registry, build.Repository)
}

// runDeleteAll deletes all artifacts (or all artifacts of --kind) from the local catalog.
func runDeleteAll(ctx context.Context, opts *DeleteOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if opts.Origin != "" {
		err := errors.New("--all cannot be used with --origin")
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	kinds, err := parseKindSelectorFlag(ctx, opts.Kind)
	if err != nil {
		return err
	}
	targetKinds := effectiveInspectKinds(kinds)

	kvxOpts := opts.kvxOptions(ctx)
	shouldKvx := cmdutil.ShouldUseKvx(kvxOpts)

	// Confirm action unless --yes (-y) or --dry-run is set; --quiet only suppresses output.
	if !opts.Yes && !opts.DryRun {
		in := input.FromContext(ctx)
		if in == nil && opts.IOStreams != nil {
			in = input.New(opts.IOStreams, opts.CliParams).WithContext(ctx)
		}
		if in == nil {
			return fmt.Errorf("input not initialized in context")
		}
		confirmed, err := in.Confirm(input.NewConfirmOptions().
			WithPrompt("Delete all artifacts from the local catalog?").
			WithDefault(false))
		if err != nil {
			err := fmt.Errorf("failed to read confirmation: %w", err)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		if !confirmed {
			if shouldKvx {
				out := DeleteAllOutput{
					References: []string{},
					Cancelled:  true,
				}
				if wErr := cmdutil.WriteKvxResult(kvxOpts, out); wErr != nil {
					if w != nil {
						w.Errorf("%v", wErr)
					}
					return exitcode.WithCode(wErr, exitcode.GeneralError)
				}
				return nil
			}
			w.Info("Delete cancelled")
			return nil
		}
	}

	localCatalog, err := catalog.NewLocalCatalog(*lgr)
	if err != nil {
		w.Errorf("failed to open catalog: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	var deleted, failed int
	refs := make([]string, 0)
	for _, kind := range targetKinds {
		artifacts, listErr := localCatalog.List(ctx, kind, "")
		if listErr != nil {
			lgr.V(1).Info("failed to list artifacts", "kind", kind, "error", listErr)
			failed++
			continue
		}
		for _, info := range artifacts {
			if opts.DryRun {
				if !shouldKvx {
					w.Infof("Would delete %s from local catalog", info.Reference.String())
				}
				refs = append(refs, info.Reference.String())
				deleted++
				continue
			}
			if delErr := localCatalog.Delete(ctx, info.Reference); delErr != nil {
				lgr.V(1).Info("failed to delete artifact", "ref", info.Reference.String(), "error", delErr)
				failed++
				continue
			}
			refs = append(refs, info.Reference.String())
			deleted++
		}
	}

	if opts.DryRun {
		if failed > 0 && !kvx.IsQuietFormat(kvxOpts.Format) {
			w.Warningf("Failed to list %d artifact kind(s); preview may be incomplete", failed)
		}
		if shouldKvx {
			out := DeleteAllOutput{
				Deleted:    deleted,
				Failed:     failed,
				References: refs,
				DryRun:     true,
			}
			if wErr := cmdutil.WriteKvxResult(kvxOpts, out); wErr != nil {
				if w != nil {
					w.Errorf("%v", wErr)
				}
				return exitcode.WithCode(wErr, exitcode.GeneralError)
			}
			return nil
		}
		if deleted == 0 && failed == 0 {
			w.Infof("No artifacts in local catalog")
		} else if deleted > 0 {
			w.Infof("Would delete %d artifact(s) from local catalog", deleted)
		}
		return nil
	}

	if failed > 0 && !kvx.IsQuietFormat(kvxOpts.Format) {
		w.Warningf("Failed to delete %d artifact(s); check logs for details", failed)
	}

	if shouldKvx {
		out := DeleteAllOutput{
			Deleted:    deleted,
			Failed:     failed,
			References: refs,
		}
		if wErr := cmdutil.WriteKvxResult(kvxOpts, out); wErr != nil {
			if w != nil {
				w.Errorf("%v", wErr)
			}
			return exitcode.WithCode(wErr, exitcode.GeneralError)
		}
		return nil
	}

	if deleted == 0 && failed == 0 {
		w.Infof("No artifacts in local catalog")
	} else if deleted > 0 {
		w.Successf("Deleted %d artifact(s) from local catalog", deleted)
	}

	return nil
}
