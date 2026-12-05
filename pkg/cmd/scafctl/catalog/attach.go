// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// AttachOptions holds options for the attach command.
type AttachOptions struct {
	Reference    string // Subject artifact reference (name@version or full OCI ref)
	Kind         string // Artifact kind (--kind/-k: solution, provider, auth-handler, plugin)
	File         string // Path to the file to attach (--file)
	ArtifactType string // Media type of the attachment (--type)
	Catalog      string // Target catalog (URL or config name, --catalog)
	Insecure     bool   // Allow HTTP (--insecure)
	CliParams    *settings.Run
	IOStreams    *terminal.IOStreams
	flags.KvxOutputFlags
}

// AttachOutput represents the structured output of an attach operation.
type AttachOutput struct {
	Name         string `json:"name"         yaml:"name"         doc:"Subject artifact name" maxLength:"255" example:"my-solution"`
	Version      string `json:"version"      yaml:"version"      doc:"Subject artifact version or digest" maxLength:"128" example:"1.0.0"`
	Kind         string `json:"kind"         yaml:"kind"         doc:"Subject artifact kind" maxLength:"32" example:"solution"`
	ArtifactType string `json:"artifactType" yaml:"artifactType" doc:"Media type of the attached referrer" maxLength:"255" example:"application/spdx+json"`
	Digest       string `json:"digest"       yaml:"digest"       doc:"SHA-256 digest of the attached manifest" maxLength:"128" example:"sha256:abcdef1234567890"`
	Size         int64  `json:"size"         yaml:"size"         doc:"Size of the attached descriptor in bytes" maximum:"1099511627776" example:"4096"`
	Catalog      string `json:"catalog"      yaml:"catalog"      doc:"Target catalog name or registry" maxLength:"512" example:"ghcr.io/example"`
}

// CommandAttach creates the attach command.
func CommandAttach(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	bin := cliBinaryName(cliParams)
	options := &AttachOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	cmd := &cobra.Command{
		Use:   "attach <name@version>",
		Short: "Attach an artifact (e.g., SBOM) to a remote catalog entry",
		Long: heredoc.Docf(`
			Attach a file to an existing artifact in a remote OCI registry using
			the OCI referrers mechanism.

			The attached file becomes a separate OCI artifact whose manifest
			references the subject artifact via the Subject field. Registries
			that support the OCI Referrers API automatically index these
			relationships.

			When --kind (-k) is omitted, the subject artifact's kind is resolved
			automatically in the remote catalog if unique.

			Common attachment types:
			  - SBOM:       application/spdx+json
			  - Signature:  application/vnd.cncf.notary.signature
			  - Provenance: application/vnd.in-toto+json

			Examples:
			  # Attach an SPDX SBOM
			  %[1]s catalog attach my-solution@1.0.0 --file sbom.spdx.json --type application/spdx+json

			  # Attach to a provider plugin in a specific catalog
			  %[1]s catalog attach github@1.0.0 -k provider --file sbom.spdx.json --type application/spdx+json --catalog ghcr.io/myorg
		`, bin),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			options.Reference = args[0]
			options.AppName = bin
			return runAttach(cmd.Context(), options)
		},
	}

	cmd.Flags().StringVarP(&options.Kind, "kind", "k", "", "Artifact kind (solution, provider, auth-handler, or 'plugin')")
	cmd.Flags().StringVarP(&options.File, "file", "f", "", "Path to the file to attach (required)")
	cmd.Flags().StringVarP(&options.ArtifactType, "type", "t", "", "Media type of the attachment (required)")
	cmd.Flags().StringVarP(&options.Catalog, "catalog", "c", "", catalogFlagUsage)
	cmd.Flags().BoolVar(&options.Insecure, "insecure", false, "Allow insecure HTTP connections")
	flags.AddKvxOutputFlagsToStruct(cmd, &options.KvxOutputFlags)

	_ = cmd.MarkFlagRequired("file")
	_ = cmd.MarkFlagRequired("type")

	return cmd
}

func runAttach(ctx context.Context, opts *AttachOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	noColor := opts.CliParams != nil && opts.CliParams.NoColor
	bin := cliBinaryName(opts.CliParams)
	kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
		kvx.WithIOStreams(opts.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(bin+" catalog attach"),
	)
	if flags.ShouldUseKvx(&opts.KvxOutputFlags) {
		if err := flags.ValidateMutatingOutputOptions(kvxOpts); err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	kinds, err := parseKindSelectorFlag(ctx, opts.Kind)
	if err != nil {
		return err
	}

	var (
		ref           catalog.Reference
		registry      string
		repository    string
		displayTarget string
		allowKindless bool
	)

	if looksLikeRemoteReference(opts.Reference) {
		if opts.Catalog != "" {
			w.Errorf("%v", ErrCatalogWithRemoteReference)
			return exitcode.WithCode(ErrCatalogWithRemoteReference, exitcode.InvalidInput)
		}
		remoteRef, parseErr := catalog.ParseRemoteReference(opts.Reference)
		if parseErr != nil {
			w.Errorf("invalid reference %q: %v", opts.Reference, parseErr)
			return exitcode.WithCode(parseErr, exitcode.InvalidInput)
		}
		if remoteRef.Tag == "" {
			w.Error("version required: use format 'registry/repo/kind/name@version'")
			return exitcode.WithCode(errors.New("version required"), exitcode.InvalidInput)
		}
		if len(kinds) > 0 && remoteRef.Kind != "" && !containsKind(kinds, remoteRef.Kind) {
			conflictErr := fmt.Errorf("--kind %q conflicts with artifact kind %q in remote reference %q", opts.Kind, remoteRef.Kind, opts.Reference)
			w.Errorf("%v", conflictErr)
			return exitcode.WithCode(conflictErr, exitcode.InvalidInput)
		}
		ref, parseErr = remoteRef.ToReference()
		if parseErr != nil {
			w.Errorf("invalid reference %q: %v", opts.Reference, parseErr)
			return exitcode.WithCode(parseErr, exitcode.InvalidInput)
		}
		if len(kinds) == 1 && ref.Kind == "" {
			ref.Kind = kinds[0]
		}
		allowKindless = remoteRef.Kind == "" && len(kinds) == 0
		registry = remoteRef.Registry
		repository = remoteRef.Repository
		displayTarget = registry
	} else {
		_, version := catalog.ParseNameVersion(opts.Reference)
		if version == "" {
			w.Error("version required: use format 'name@version' (e.g., 'my-solution@1.0.0')")
			return exitcode.Errorf("version required")
		}

		var singleKind catalog.ArtifactKind
		if len(kinds) == 1 {
			singleKind = kinds[0]
		}
		ref, err = catalog.ParseReference(singleKind, opts.Reference)
		if err != nil {
			w.Errorf("invalid reference %q: %v", opts.Reference, err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
	}

	// Read attachment file before network operations.
	data, err := os.ReadFile(opts.File)
	if err != nil {
		w.Errorf("failed to read file %q: %v", opts.File, err)
		return exitcode.WithCode(err, exitcode.FileNotFound)
	}

	catalogIdentity := opts.Catalog
	if registry == "" {
		catalogURL, resolveErr := catalog.ResolveCatalogURL(ctx, opts.Catalog)
		if resolveErr != nil {
			w.Errorf("%v", resolveErr)
			return exitcode.WithCode(resolveErr, exitcode.InvalidInput)
		}
		registry, repository = catalog.ParseCatalogURL(catalogURL)
		if registry == "" {
			err = fmt.Errorf("invalid catalog URL: %s", catalogURL)
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		displayTarget = catalog.ResolveCatalogDisplayName(ctx, opts.Catalog)
		if catalogIdentity == "" {
			catalogIdentity = displayTarget
		}
	}

	credStore, err := catalog.NewCredentialStoreFromContext(ctx, *lgr)
	if err != nil {
		lgr.V(1).Info("failed to create credential store, using anonymous auth", "error", err.Error())
	}

	authHandler := resolveAuthHandler(ctx, registry, catalogIdentity)
	authScope := resolveAuthScope(ctx, registry, catalogIdentity)

	remoteCatalog, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
		Name:            displayTarget,
		Registry:        registry,
		Repository:      repository,
		CredentialStore: credStore,
		AuthHandler:     authHandler,
		AuthScope:       authScope,
		Insecure:        resolveCatalogInsecure(ctx, registry, catalogIdentity, opts.Insecure),
		Logger:          *lgr,
	})
	if err != nil {
		w.Errorf("failed to create remote catalog: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	// Resolve subject kind when not explicitly specified.
	if ref.Kind == "" {
		info, resolveErr := catalog.ResolveCatalogKinds(ctx, remoteCatalog, ref, effectiveInspectKinds(kinds))
		if resolveErr == nil {
			ref.Kind = info.Reference.Kind
		} else {
			var ambKind *catalog.AmbiguousKindError
			if errors.As(resolveErr, &ambKind) {
				ambErr := fmt.Errorf("artifact %q matches multiple kinds (%s); specify --kind", opts.Reference, joinKinds(ambKind.Kinds))
				w.Errorf("%v", ambErr)
				return exitcode.WithCode(ambErr, exitcode.InvalidInput)
			}
			if !catalog.IsNotFound(resolveErr) {
				w.Errorf("failed to resolve artifact: %v", resolveErr)
				hintOnCatalogAuthError(ctx, w, registry, catalogIdentity, remoteCatalog.AuthHandlerName(), resolveErr)
				return exitcode.WithCode(resolveErr, exitcode.CatalogError)
			}
			if !allowKindless {
				w.Errorf("artifact %q not found in remote catalog", opts.Reference)
				return exitcode.WithCode(resolveErr, exitcode.FileNotFound)
			}
		}
	}

	useKvx := flags.ShouldUseKvx(&opts.KvxOutputFlags)
	if !useKvx {
		w.Infof("Attaching %s to %s@%s...", opts.ArtifactType, ref.Name, ref.VersionOrDigest())
	} else if !kvx.IsQuietFormat(kvx.OutputFormat(opts.Output)) {
		w.Stepf("Attaching %s to %s@%s...", opts.ArtifactType, ref.Name, ref.VersionOrDigest())
	}

	desc, err := remoteCatalog.Attach(ctx, ref, opts.ArtifactType, data, nil)
	if err != nil {
		if catalog.IsNotFound(err) {
			w.Errorf("artifact %q not found in remote catalog", opts.Reference)
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
		w.Errorf("failed to attach artifact: %v", err)
		hintOnCatalogAuthError(ctx, w, registry, catalogIdentity, remoteCatalog.AuthHandlerName(), err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	if !useKvx {
		w.Successf("Attached %s (%s)", opts.ArtifactType, desc.Digest.String())
		return nil
	}

	return kvxOpts.Write(AttachOutput{
		Name:         ref.Name,
		Version:      ref.VersionOrDigest(),
		Kind:         string(ref.Kind),
		ArtifactType: opts.ArtifactType,
		Digest:       desc.Digest.String(),
		Size:         desc.Size,
		Catalog:      displayTarget,
	})
}
