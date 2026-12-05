// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"fmt"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

const catalogFlagUsage = `Target catalog (registry URL or configured catalog name). If not specified, uses the default catalog from config.`

// PushOutput represents the structured output of a push operation.
type PushOutput struct {
	Name         string `json:"name" yaml:"name" doc:"Published artifact name" maxLength:"255" example:"my-solution"`
	Version      string `json:"version,omitempty" yaml:"version,omitempty" doc:"Published artifact version" maxLength:"128" example:"1.0.0"`
	Kind         string `json:"kind" yaml:"kind" doc:"Artifact kind" maxLength:"32" example:"solution"`
	Origin       string `json:"origin,omitempty" yaml:"origin,omitempty" doc:"Local artifact origin" maxLength:"512" example:"built"`
	Target       string `json:"target" yaml:"target" doc:"Destination repository path" maxLength:"1024" example:"ghcr.io/myorg/solutions/my-solution"`
	Digest       string `json:"digest,omitempty" yaml:"digest,omitempty" doc:"Remote manifest digest" maxLength:"128" example:"sha256:abcdef0123456789"`
	Size         int64  `json:"size,omitempty" yaml:"size,omitempty" doc:"Artifact size in bytes" maximum:"10737418240" example:"4096"`
	SBOMDigest   string `json:"sbomDigest,omitempty" yaml:"sbomDigest,omitempty" doc:"Attached SPDX SBOM digest" maxLength:"128" example:"sha256:fedcba9876543210"`
	LatestTagged bool   `json:"latestTagged,omitempty" yaml:"latestTagged,omitempty" doc:"Whether the artifact was tagged as latest"`
	DryRun       bool   `json:"dryRun,omitempty" yaml:"dryRun,omitempty" doc:"Whether this was a dry run"`
}

// PushOptions holds options for the push command.
type PushOptions struct {
	Reference  string // Artifact reference (full remote reference, or short name[@version] with -c/--catalog or kind subcommands)
	Catalog    string // Target catalog (URL or configured catalog name)
	TargetName string // Optional name@version the artifact is published as in the remote (--as)
	Kind       string // Artifact kind (--kind/-k or set by the kind subcommands)
	Force      bool   // Overwrite existing (--force)
	DryRun     bool   // Show what would be pushed without pushing (--dry-run)
	Insecure   bool   // Allow HTTP (--insecure)
	NoSBOM     bool   // Explicitly disable SBOM generation (--no-sbom)
	Latest     bool   // Tag the pushed version as "latest" (--latest)
	CliParams  *settings.Run
	IOStreams  *terminal.IOStreams
	flags.KvxOutputFlags
}

func (o *PushOptions) kvxOptions(ctx context.Context) *kvx.OutputOptions {
	appName := o.AppName
	if appName == "" {
		appName = cliBinaryName(o.CliParams) + " catalog push"
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	return flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
	)
}

// CommandPush creates the push command.
func CommandPush(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	binaryName := cliBinaryName(cliParams)
	options := &pushKindOptions{
		PushOptions: PushOptions{
			CliParams:      cliParams,
			IOStreams:      ioStreams,
			KvxOutputFlags: flags.KvxOutputFlags{AppName: binaryName + " catalog push"},
		},
	}

	cmd := &cobra.Command{
		Use:   "push <reference>",
		Short: "Push an artifact to a remote registry",
		Long: heredoc.Docf(`
			Push a catalog artifact from the local catalog to a remote OCI registry.

			The artifact must exist in the local catalog. Use '%[1]s package' to
			create artifacts from solution files or plugin binaries.

			The root push command accepts full remote OCI references, or short
			references (<name[@version]>) when --catalog (-c) or --kind (-k) is
			provided. When pushing a short reference on the root command, the artifact
			kind is resolved automatically from the local catalog if unique. Pass
			--kind (-k) or use kind subcommands to disambiguate when multiple kinds
			share the same name or to push to the default catalog without -c:
			  - %[1]s catalog push solution <name[@version]>
			  - %[1]s catalog push provider <name[@version]>
			  - %[1]s catalog push auth-handler <name[@version]>

			If no version is specified, the latest local version is pushed.

			When the same name and version exists in the local catalog under several
			origins (built locally, or pulled from different registries), use --origin
			to choose which copy to push.

			When using --as, the target must be a concrete name@version, which is
			the name the artifact is published under in the remote. Bare names, the
			latest alias, and digest pins are rejected.

			Examples:
			  # Push using a full remote reference
			  %[1]s catalog push ghcr.io/myorg/solutions/my-solution@1.0.0

			  # Push a short reference to a target catalog (kind auto-detected)
			  %[1]s catalog push my-solution@1.0.0 -c ghcr.io/myorg

			  # Push the locally built copy when several origins hold this version
			  %[1]s catalog push ghcr.io/myorg/solutions/my-solution@1.0.0 --origin built

			  # Publish under a different name and version
			  %[1]s catalog push ghcr.io/myorg/solutions/my-solution@1.0.0 --as production-solution@1.0.0

			  # Force overwrite existing
			  %[1]s catalog push ghcr.io/myorg/solutions/my-solution@1.0.0 --force
		`, binaryName),

		Args:         rootArgs("push", binaryName, flags.RequireArg("reference", binaryName+" catalog push ghcr.io/myorg/solutions/my-solution@1.0.0")),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := reportUnknownKind(cmd, "push", binaryName, args); err != nil {
				return err
			}
			options.Reference = args[0]
			options.FormatExplicit = cmd.Flags().Changed("output")
			options.AppName = cliBinaryName(cliParams) + " catalog push"
			return runPush(cmd.Context(), options)
		},
	}

	cmd.PersistentFlags().StringVar(&options.Origin, "origin", "", pushOriginFlagUsage)
	cmd.PersistentFlags().StringVar(&options.TargetName, "as", "", "Publish under a different name and version, as name@version (e.g. my-solution@2.0.0)")
	cmd.PersistentFlags().BoolVar(&options.Force, "force", false, "Overwrite existing artifact in remote")
	cmd.PersistentFlags().BoolVar(&options.DryRun, "dry-run", false, "Show what would be pushed without actually pushing")
	cmd.PersistentFlags().BoolVar(&options.Insecure, "insecure", false, "Allow insecure HTTP connections")
	cmd.PersistentFlags().BoolVar(&options.Latest, "latest", false, "Tag the pushed version as 'latest' in the remote registry")
	cmd.Flags().StringVarP(&options.Catalog, "catalog", "c", "", "Destination catalog (registry URL or configured catalog name) for short references")
	cmd.Flags().StringVarP(&options.Kind, "kind", "k", "", "Artifact kind (solution, provider, auth-handler, or 'plugin')")
	cmd.Flags().BoolVar(&options.NoSBOM, "no-sbom", false, "Disable automatic SBOM generation (solutions generate SBOMs by default)")
	flags.AddKvxOutputFlagsToStruct(cmd, &options.KvxOutputFlags)
	addPushKindCommands(cmd, cliParams, ioStreams, options)

	return cmd
}

// runPush pushes the local artifact named by a full remote reference (or a
// short reference paired with --catalog) to its destination registry.
func runPush(ctx context.Context, opts *pushKindOptions) error {
	return runKind(ctx, "push", opts.Reference, opts,
		validatePushRoot,
		buildPushRemoteReference,
		runPushResolvedBuiltReference)
}

func buildPushRemoteReference(ctx context.Context, opts *pushKindOptions) (pushReferenceBuild, error) {
	w := writer.FromContext(ctx)

	if !looksLikeRemoteReference(opts.Reference) {
		w.Verbosef("Pushing short reference to catalog %q", opts.Catalog)
		build, err := newPushReferenceBuilder(ctx, opts).
			parseShortReference().
			rejectDigest().
			parseOrigin().
			parseTarget().
			resolveCatalogLocation().
			Build()
		if err != nil {
			return pushReferenceBuild{}, err
		}
		verboseRefInfo(w, build.Reference.Name, string(build.Reference.Kind), build.Reference.VersionOrDigest())
		return build, nil
	}

	w.Verbose("Pushing to full OCI reference")

	build, err := newPushReferenceBuilder(ctx, opts).
		parseRemoteReference().
		rejectDigest().
		parseOrigin().
		parseTarget().
		Build()
	if err != nil {
		return pushReferenceBuild{}, err
	}

	verboseRefInfo(w, build.Reference.Name, string(build.Reference.Kind), build.Reference.VersionOrDigest())

	return build, nil
}

// validatePushRoot performs pure option checks for the root push command: a
// full remote reference must name its artifact kind (in the path or via --kind)
// and cannot be combined with --catalog, while a short reference requires
// --catalog or --kind on the root command. It returns plain errors; runKind
// assigns the exit code.
func validatePushRoot(opts *pushKindOptions) error {
	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		return err
	}
	kinds, ok := catalog.ExpandKindSelector(opts.Kind)
	if !ok {
		return &catalog.InvalidReferenceError{
			Input:   opts.Kind,
			Message: fmt.Sprintf("invalid kind %q: must be 'solution', 'provider', 'auth-handler', or 'plugin'", opts.Kind),
		}
	}

	if !looksLikeRemoteReference(opts.Reference) {
		if opts.Catalog == "" && opts.Kind == "" {
			return fmt.Errorf("%w; pass --catalog (-c), --kind (-k), or use '%s catalog push <kind> <name[@version]>' for short references",
				ErrRemoteReferenceRequired, cliBinaryName(opts.CliParams))
		}
		return validateTargetName(catalog.Reference{}, opts.TargetName)
	}

	if opts.Catalog != "" {
		return ErrCatalogWithRemoteReference
	}

	remoteRef, err := catalog.ParseRemoteReference(opts.Reference)
	if err != nil {
		return fmt.Errorf("invalid reference: %w", err)
	}

	ref, err := remoteRef.ToReference()
	if err != nil {
		return fmt.Errorf("invalid reference: %w", err)
	}

	if len(kinds) > 0 && ref.Kind != "" && !containsKind(kinds, ref.Kind) {
		return &catalog.InvalidReferenceError{
			Input:   opts.Reference,
			Message: fmt.Sprintf("--kind %q conflicts with artifact kind %q in remote reference", opts.Kind, ref.Kind),
		}
	}
	if len(kinds) == 1 && ref.Kind == "" {
		ref.Kind = kinds[0]
	}

	if ref.Kind == "" && len(kinds) == 0 {
		return &catalog.InvalidReferenceError{
			Input:   opts.Reference,
			Message: "reference must include the artifact kind, e.g. ghcr.io/myorg/solutions/my-solution@1.0.0",
		}
	}

	return validateTargetName(ref, opts.TargetName)
}

// shouldAttachSBOM reports whether an SBOM should be generated and attached
// for the given artifact kind. SBOMs are generated by default for solutions
// (or when kind is unset) and can be opted out with --no-sbom.
func shouldAttachSBOM(kind catalog.ArtifactKind, noSBOM bool) bool {
	if noSBOM {
		return false
	}
	return kind == catalog.ArtifactKindSolution || kind == ""
}
