// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	_ "embed"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	catversion "github.com/oakwood-commons/scafctl/pkg/catalog/version"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed catalog_inspect_schema.json
var catalogInspectSchema []byte

//go:embed referrers_schema.json
var referrersSchema []byte

func inspectDetailColumnHints() map[string]tui.ColumnHint {
	return map[string]tui.ColumnHint{
		"key":   {DisplayName: "Key"},
		"value": {DisplayName: "Value"},
	}
}

func referrersColumnHints() map[string]tui.ColumnHint {
	return map[string]tui.ColumnHint{
		"artifactType": {DisplayName: "Artifact Type", MaxWidth: 32, Flex: true, Priority: 20, Required: true},
		"digest":       {DisplayName: "Digest", MaxWidth: 22, Priority: 15, Required: true},
		"size":         {DisplayName: "Size", MaxWidth: 10, Align: "right", Format: "bytes", Priority: 10},
		"annotations":  {Hidden: true},
	}
}

// InspectOptions holds options for the inspect command.
type InspectOptions struct {
	Reference         string
	Kind              string // Artifact kind (--kind/-k: solution, provider, auth-handler, plugin)
	Catalog           string // Remote catalog (URL or config name, --catalog)
	Local             bool   // Restrict lookup to local catalog only (--local)
	VersionConstraint string // Semver version constraint (--version)
	PreRelease        bool   // Include pre-release versions (--pre-release)
	Referrers         bool   // Show referrers (--referrers)
	ArtifactType      string // Filter referrers by artifact type (--artifact-type)
	Insecure          bool   // Allow HTTP (--insecure)
	CliParams         *settings.Run
	IOStreams         *terminal.IOStreams
	flags.KvxOutputFlags
}

// ArtifactDetail represents detailed artifact information.
type ArtifactDetail struct {
	Name        string            `json:"name" yaml:"name"`
	Version     string            `json:"version" yaml:"version"`
	Kind        string            `json:"kind" yaml:"kind"`
	Digest      string            `json:"digest" yaml:"digest"`
	Size        int64             `json:"size" yaml:"size"`
	CreatedAt   string            `json:"createdAt" yaml:"createdAt"`
	Origin      string            `json:"origin,omitempty" yaml:"origin,omitempty"`
	Catalog     string            `json:"catalog" yaml:"catalog"`
	Annotations map[string]string `json:"annotations,omitempty" yaml:"annotations,omitempty"`
}

// CommandInspect creates the inspect command.
func CommandInspect(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	bin := cliBinaryName(cliParams)
	options := &InspectOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}
	options.AppName = bin

	cmd := &cobra.Command{
		Use:          "inspect <name[@version]>",
		Aliases:      []string{"info", "show"},
		Short:        "Show detailed information about an artifact",
		SilenceUsage: true,
		Long: heredoc.Docf(`
			Show detailed information about a catalog artifact.

			If no version is specified, shows the latest version.

			By default, resolves short references across the ordered catalog chain
			(local catalog first, then the configured default remote catalog, then
			the official catalog fallback -- matching '%[1]s catalog list'). Use
			--local to inspect only from the local catalog, --catalog to inspect
			from a single named remote catalog, or provide a full OCI reference to
			inspect directly from a remote registry.

			Use --referrers to list all artifacts attached to this artifact
			(SBOMs, signatures, provenance, etc.) via the OCI referrers mechanism.

			Examples:
			  # Inspect latest version across the catalog chain
			  %[1]s catalog inspect my-solution

			  # Inspect specific version from the local catalog only
			  %[1]s catalog inspect my-solution@1.0.0 --local

			  # Inspect a provider plugin
			  %[1]s catalog inspect exec --kind provider

			  # Include pre-release versions when resolving latest or a version range
			  %[1]s catalog inspect exec -k provider --pre-release

			  # Inspect from a named remote catalog
			  %[1]s catalog inspect my-solution@1.0.0 --catalog my-registry

			  # Inspect via full OCI reference
			  %[1]s catalog inspect ghcr.io/myorg/solutions/my-solution@1.0.0

			  # Output as YAML
			  %[1]s catalog inspect my-solution -o yaml

			  # List referrers (attached artifacts) from a remote catalog
			  %[1]s catalog inspect my-solution@1.0.0 --referrers --catalog ghcr.io/myorg

			  # Filter referrers by type
			  %[1]s catalog inspect my-solution@1.0.0 --referrers --artifact-type application/spdx+json --catalog ghcr.io/myorg
		`, bin),
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			options.Reference = args[0]

			if _, err := parseKindSelectorFlag(cmd.Context(), options.Kind); err != nil {
				return err
			}

			if options.Local && options.Catalog != "" {
				w := writer.FromContext(cmd.Context())
				err := fmt.Errorf("cannot use --local with --catalog")
				if w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			if options.Local && looksLikeRemoteReference(options.Reference) {
				w := writer.FromContext(cmd.Context())
				err := fmt.Errorf("cannot use --local with a full remote reference")
				if w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			if options.Local && options.Referrers {
				w := writer.FromContext(cmd.Context())
				err := fmt.Errorf("--referrers cannot be used with the local catalog (referrers are a remote registry feature)")
				if w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			// Validate --version constraint vs @version early (before branching)
			if err := validateVersionConstraint(options.Reference, options.VersionConstraint); err != nil {
				w := writer.FromContext(cmd.Context())
				if w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			// --version and --pre-release are not supported with --referrers
			if options.Referrers && options.VersionConstraint != "" {
				w := writer.FromContext(cmd.Context())
				err := fmt.Errorf("--version cannot be used with --referrers")
				if w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}
			if options.Referrers && options.PreRelease {
				w := writer.FromContext(cmd.Context())
				err := fmt.Errorf("--pre-release cannot be used with --referrers")
				if w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			noColor := cliParams != nil && cliParams.NoColor
			kvxOpts := flags.ToKvxOutputOptions(&options.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputContext(cmd.Context()),
				kvx.WithOutputNoColor(noColor),
			)
			if options.Referrers {
				return runInspectReferrers(cmd.Context(), options, kvxOpts)
			}
			return runInspect(cmd.Context(), options, kvxOpts)
		},
	}

	flags.AddKvxOutputFlagsToStruct(cmd, &options.KvxOutputFlags)
	cmd.Flags().StringVarP(&options.Kind, "kind", "k", "", "Artifact kind (solution, provider, auth-handler, or 'plugin' for providers + auth handlers)")
	cmd.Flags().StringVarP(&options.Catalog, "catalog", "c", "", catalogFlagUsage)
	cmd.Flags().BoolVar(&options.Local, "local", false, "Inspect only from the local catalog")
	cmd.Flags().StringVar(&options.VersionConstraint, "version", "", "Semver version constraint (e.g., ^1.0.0, ~2.1, >=1.0 <3.0)")
	cmd.Flags().BoolVar(&options.PreRelease, "pre-release", false, "Include pre-release versions (e.g. 1.0.0-beta.1)")
	cmd.Flags().BoolVar(&options.Referrers, "referrers", false, "List artifacts attached via OCI referrers (SBOMs, signatures, etc.)")
	cmd.Flags().StringVar(&options.ArtifactType, "artifact-type", "", "Filter referrers by artifact type (e.g., application/spdx+json)")
	cmd.Flags().BoolVar(&options.Insecure, "insecure", false, "Allow insecure HTTP connections")

	return cmd
}

// allInspectKinds lists the artifact kinds probed in canonical order when
// --kind is omitted.
var allInspectKinds = []catalog.ArtifactKind{
	catalog.ArtifactKindSolution,
	catalog.ArtifactKindProvider,
	catalog.ArtifactKindAuthHandler,
}

func effectiveInspectKinds(kinds []catalog.ArtifactKind) []catalog.ArtifactKind {
	if len(kinds) == 0 {
		return allInspectKinds
	}
	return kinds
}

func runInspect(ctx context.Context, opts *InspectOptions, outputOpts *kvx.OutputOptions) error {
	kinds, err := parseKindSelectorFlag(ctx, opts.Kind)
	if err != nil {
		return err
	}

	if opts.PreRelease {
		ctx = catalog.WithIncludePreRelease(ctx)
	}

	// Full OCI reference: inspect directly from a remote registry.
	if looksLikeRemoteReference(opts.Reference) {
		return runInspectRemote(ctx, opts, kinds, outputOpts)
	}

	// Explicit --catalog flag: inspect from a named remote catalog ("local" routes to local-only).
	if opts.Catalog != "" {
		if strings.EqualFold(opts.Catalog, catalog.LocalCatalogName) {
			return runInspectLocalOnly(ctx, opts, kinds, outputOpts)
		}
		return runInspectFromCatalog(ctx, opts, kinds, outputOpts)
	}

	if opts.Local {
		return runInspectLocalOnly(ctx, opts, kinds, outputOpts)
	}

	return runInspectChain(ctx, opts, kinds, outputOpts)
}

func runInspectLocalOnly(ctx context.Context, opts *InspectOptions, kinds []catalog.ArtifactKind, outputOpts *kvx.OutputOptions) error {
	w := writer.FromContext(ctx)

	info, found, err := tryInspectLocal(ctx, opts, kinds)
	if err != nil {
		return err
	}
	if !found {
		notFound := &catalog.ArtifactNotFoundError{
			Reference: catalog.Reference{Name: opts.Reference},
			Catalog:   catalog.LocalCatalogName,
		}
		if opts.VersionConstraint != "" {
			name, _ := catalog.ParseNameVersion(opts.Reference)
			w.Errorf("no versions of %q match constraint %q", name, opts.VersionConstraint)
			return exitcode.WithCode(fmt.Errorf("no matching version"), exitcode.FileNotFound)
		}
		w.Errorf("artifact %q not found in catalog", opts.Reference)
		return exitcode.WithCode(notFound, exitcode.FileNotFound)
	}
	return writeInspectDetail(info, outputOpts)
}

// runInspectChain checks the local catalog first (zero network I/O on local hit),
// then walks DefaultListCatalogs (default -> official) as best-effort fallbacks
// when -c/--catalog was not explicitly supplied.
func runInspectChain(ctx context.Context, opts *InspectOptions, kinds []catalog.ArtifactKind, outputOpts *kvx.OutputOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	info, found, err := tryInspectLocal(ctx, opts, kinds)
	if err != nil {
		return err
	}
	if found {
		return writeInspectDetail(info, outputOpts)
	}

	if cfg := appconfig.FromContext(ctx); cfg != nil {
		targetKinds := effectiveInspectKinds(kinds)
		for _, catCfg := range catalog.DefaultListCatalogs(cfg) {
			catKinds, serves := catalog.FilterCatalogKinds(catCfg, targetKinds)
			if !serves {
				w.Verbosef("Skipping remote catalog %q (configured artifactKinds do not include requested kind).", catCfg.Name)
				continue
			}

			w.Verbosef("Checking remote catalog %q...", catCfg.Name)
			remoteInfo, remoteFound, remoteErr := tryInspectFallbackRemote(ctx, opts, catCfg, catKinds)
			if remoteErr != nil {
				var ambKind *catalog.AmbiguousKindError
				if errors.As(remoteErr, &ambKind) {
					ambMsg := fmt.Errorf("artifact %q matches multiple kinds (%s); specify --kind", opts.Reference, joinKinds(ambKind.Kinds))
					w.Errorf("%v", ambMsg)
					return exitcode.WithCode(ambMsg, exitcode.InvalidInput)
				}
				// Implicit fallback remotes are best-effort so offline environments
				// return FileNotFound rather than failing on network unreachable.
				lgr.V(1).Info("skipping unreachable or failing fallback catalog during inspect",
					"catalog", catCfg.Name, "error", remoteErr.Error())
				continue
			}
			if remoteFound {
				return writeInspectDetail(remoteInfo, outputOpts)
			}
		}
	}

	notFound := &catalog.ArtifactNotFoundError{
		Reference: catalog.Reference{Name: opts.Reference},
		Catalog:   catalog.LocalCatalogName,
	}
	if opts.VersionConstraint != "" {
		name, _ := catalog.ParseNameVersion(opts.Reference)
		w.Errorf("no versions of %q match constraint %q", name, opts.VersionConstraint)
		return exitcode.WithCode(fmt.Errorf("no matching version"), exitcode.FileNotFound)
	}
	w.Errorf("artifact %q not found in catalog", opts.Reference)
	return exitcode.WithCode(notFound, exitcode.FileNotFound)
}

func tryInspectLocal(ctx context.Context, opts *InspectOptions, kinds []catalog.ArtifactKind) (catalog.ArtifactInfo, bool, error) {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	ref, err := catalog.ParseReference("", opts.Reference)
	if err != nil {
		w.Errorf("invalid reference %q: %v", opts.Reference, err)
		return catalog.ArtifactInfo{}, false, exitcode.WithCode(err, exitcode.InvalidInput)
	}

	localCatalog, err := catalog.NewLocalCatalog(*lgr)
	if err != nil {
		w.Errorf("failed to open catalog: %v", err)
		return catalog.ArtifactInfo{}, false, exitcode.WithCode(err, exitcode.CatalogError)
	}

	probeKinds := effectiveInspectKinds(kinds)

	if opts.VersionConstraint != "" {
		var matches []catalog.ArtifactInfo
		var matchedKinds []catalog.ArtifactKind
		for _, k := range probeKinds {
			artifacts, listErr := localCatalog.List(ctx, k, ref.Name)
			if listErr != nil {
				w.Errorf("failed to list versions: %v", listErr)
				return catalog.ArtifactInfo{}, false, exitcode.WithCode(listErr, exitcode.CatalogError)
			}
			filtered, filterErr := catversion.FilterArtifacts(artifacts, opts.VersionConstraint, opts.PreRelease)
			if filterErr != nil {
				w.Errorf("%v", filterErr)
				return catalog.ArtifactInfo{}, false, exitcode.WithCode(filterErr, exitcode.InvalidInput)
			}
			if len(filtered) > 0 {
				matches = append(matches, filtered[0])
				matchedKinds = append(matchedKinds, k)
			}
		}
		if len(matches) == 0 {
			return catalog.ArtifactInfo{}, false, nil
		}
		if len(matches) > 1 {
			ambErr := fmt.Errorf("%w; specify --kind", &catalog.AmbiguousKindError{Reference: ref, Kinds: matchedKinds})
			w.Errorf("%v", ambErr)
			return catalog.ArtifactInfo{}, false, exitcode.WithCode(ambErr, exitcode.InvalidInput)
		}
		w.Verbosef("Version constraint %q resolved to %s", opts.VersionConstraint, matches[0].Reference.Version.Original())
		info, resolveErr := localCatalog.Resolve(ctx, matches[0].Reference)
		if resolveErr != nil {
			if catalog.IsNotFound(resolveErr) {
				return catalog.ArtifactInfo{}, false, nil
			}
			var amb *catalog.AmbiguousArtifactError
			if errors.As(resolveErr, &amb) {
				w.Errorf("%v\n%s", resolveErr, originHint(amb))
				return catalog.ArtifactInfo{}, false, exitcode.WithCode(resolveErr, exitcode.InvalidInput)
			}
			w.Errorf("failed to resolve artifact: %v", resolveErr)
			return catalog.ArtifactInfo{}, false, exitcode.WithCode(resolveErr, exitcode.CatalogError)
		}
		return info, true, nil
	}

	info, resolveErr := localCatalog.ResolveKinds(ctx, ref, probeKinds)
	if resolveErr != nil {
		if catalog.IsNotFound(resolveErr) {
			return catalog.ArtifactInfo{}, false, nil
		}
		var ambKind *catalog.AmbiguousKindError
		if errors.As(resolveErr, &ambKind) {
			ambErr := fmt.Errorf("artifact %q matches multiple kinds (%s); specify --kind", opts.Reference, joinKinds(ambKind.Kinds))
			w.Errorf("%v", ambErr)
			return catalog.ArtifactInfo{}, false, exitcode.WithCode(ambErr, exitcode.InvalidInput)
		}
		var amb *catalog.AmbiguousArtifactError
		if errors.As(resolveErr, &amb) {
			w.Errorf("%v\n%s", resolveErr, originHint(amb))
			return catalog.ArtifactInfo{}, false, exitcode.WithCode(resolveErr, exitcode.InvalidInput)
		}
		w.Errorf("failed to resolve artifact: %v", resolveErr)
		return catalog.ArtifactInfo{}, false, exitcode.WithCode(resolveErr, exitcode.CatalogError)
	}

	return info, true, nil
}

func tryInspectFallbackRemote(
	ctx context.Context,
	opts *InspectOptions,
	catCfg appconfig.CatalogConfig,
	kinds []catalog.ArtifactKind,
) (catalog.ArtifactInfo, bool, error) {
	lgr := logger.FromContext(ctx)

	ref, err := catalog.ParseReference("", opts.Reference)
	if err != nil {
		return catalog.ArtifactInfo{}, false, err
	}

	registry, repository := catalog.ParseCatalogURL(catCfg.URL)
	if registry == "" {
		return catalog.ArtifactInfo{}, false, fmt.Errorf("invalid catalog URL %q", catCfg.URL)
	}

	credStore, err := catalog.NewCredentialStoreFromContext(ctx, *lgr)
	if err != nil {
		lgr.V(1).Info("failed to create credential store, using anonymous auth", "error", err.Error())
	}

	authHandler := resolveAuthHandler(ctx, registry, catCfg.Name)
	authScope := resolveAuthScope(ctx, registry, catCfg.Name)

	remoteCatalog, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
		Name:            catCfg.Name,
		Registry:        registry,
		Repository:      repository,
		CredentialStore: credStore,
		AuthHandler:     authHandler,
		AuthScope:       authScope,
		Insecure:        opts.Insecure || catCfg.Insecure,
		Logger:          *lgr,
	})
	if err != nil {
		return catalog.ArtifactInfo{}, false, err
	}

	if opts.VersionConstraint != "" {
		var matches []catalog.ArtifactInfo
		var matchedKinds []catalog.ArtifactKind
		for _, k := range kinds {
			artifacts, listErr := remoteCatalog.List(ctx, k, ref.Name)
			if listErr != nil {
				if catalog.IsNotFound(listErr) {
					continue
				}
				return catalog.ArtifactInfo{}, false, listErr
			}
			filtered, filterErr := catversion.FilterArtifacts(artifacts, opts.VersionConstraint, opts.PreRelease)
			if filterErr != nil {
				return catalog.ArtifactInfo{}, false, filterErr
			}
			if len(filtered) > 0 {
				matches = append(matches, filtered[0])
				matchedKinds = append(matchedKinds, k)
			}
		}
		if len(matches) == 0 {
			return catalog.ArtifactInfo{}, false, nil
		}
		if len(matches) > 1 {
			return catalog.ArtifactInfo{}, false, &catalog.AmbiguousKindError{Reference: ref, Kinds: matchedKinds}
		}
		info, resolveErr := remoteCatalog.Resolve(ctx, matches[0].Reference)
		if resolveErr != nil {
			if catalog.IsNotFound(resolveErr) {
				return catalog.ArtifactInfo{}, false, nil
			}
			return catalog.ArtifactInfo{}, false, resolveErr
		}
		return info, true, nil
	}

	info, resolveErr := catalog.ResolveCatalogKinds(ctx, remoteCatalog, ref, kinds)
	if resolveErr != nil {
		if catalog.IsNotFound(resolveErr) {
			return catalog.ArtifactInfo{}, false, nil
		}
		return catalog.ArtifactInfo{}, false, resolveErr
	}
	return info, true, nil
}

// runInspectRemote inspects an artifact from a full OCI reference.
func runInspectRemote(ctx context.Context, opts *InspectOptions, kinds []catalog.ArtifactKind, outputOpts *kvx.OutputOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	if opts.Catalog != "" {
		w.Error("cannot use --catalog with a full remote reference")
		return exitcode.Errorf("conflicting options")
	}

	w.Verbose("Inspecting from full OCI reference")

	remoteRef, err := catalog.ParseRemoteReference(opts.Reference)
	if err != nil {
		w.Errorf("invalid reference: %v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if opts.VersionConstraint != "" && remoteRef.Tag != "" {
		conflictErr := fmt.Errorf("%w in reference %q; use one or the other", ErrVersionConstraintConflict, opts.Reference)
		w.Errorf("%v", conflictErr)
		return exitcode.WithCode(conflictErr, exitcode.InvalidInput)
	}

	if len(kinds) > 0 && remoteRef.Kind != "" && !containsKind(kinds, remoteRef.Kind) {
		conflictErr := fmt.Errorf("--kind %q conflicts with artifact kind %q in remote reference %q", opts.Kind, remoteRef.Kind, opts.Reference)
		w.Errorf("%v", conflictErr)
		return exitcode.WithCode(conflictErr, exitcode.InvalidInput)
	}

	ref, err := remoteRef.ToReference()
	if err != nil {
		w.Errorf("invalid reference: %v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if len(kinds) == 1 && ref.Kind == "" {
		ref.Kind = kinds[0]
	}

	registry := remoteRef.Registry
	repository := remoteRef.Repository

	verboseRefInfo(w, remoteRef.Name, string(ref.Kind), remoteRef.Tag)

	credStore, err := catalog.NewCredentialStoreFromContext(ctx, *lgr)
	if err != nil {
		lgr.V(1).Info("failed to create credential store, using anonymous auth", "error", err.Error())
	}

	authHandler := resolveAuthHandler(ctx, registry, "")
	authScope := catalog.AuthScopeForRegistry(ctx, registry)

	verboseRemoteInfo(ctx, w, registry, repository, authHandlerName(authHandler), authScope)

	remoteCatalog, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
		Name:            registry,
		Registry:        registry,
		Repository:      repository,
		CredentialStore: credStore,
		AuthHandler:     authHandler,
		AuthScope:       authScope,
		Insecure:        resolveCatalogInsecure(ctx, registry, "", opts.Insecure),
		Logger:          *lgr,
	})
	if err != nil {
		w.Errorf("failed to create remote catalog: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	allowKindlessFallback := remoteRef.Kind == "" && len(kinds) == 0
	probeKinds := effectiveInspectKinds(kinds)
	if opts.VersionConstraint != "" {
		resolved, constraintErr := resolveInspectRemoteConstraint(ctx, w, remoteCatalog, registry, opts.Reference, ref, probeKinds, opts.VersionConstraint, opts.PreRelease)
		if constraintErr != nil {
			return constraintErr
		}
		ref = resolved
		allowKindlessFallback = false
	}

	info, err := resolveInspectRemote(
		ctx,
		w,
		remoteCatalog,
		registry,
		fmt.Sprintf("artifact %q not found in remote catalog", opts.Reference),
		opts.Reference,
		ref,
		probeKinds,
		allowKindlessFallback,
	)
	if err != nil {
		return err
	}

	return writeInspectDetail(info, outputOpts)
}

// runInspectFromCatalog inspects an artifact from an explicitly specified remote catalog.
func runInspectFromCatalog(ctx context.Context, opts *InspectOptions, kinds []catalog.ArtifactKind, outputOpts *kvx.OutputOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	w.Verbosef("Inspecting from catalog %q", opts.Catalog)

	var singleKind catalog.ArtifactKind
	if len(kinds) == 1 {
		singleKind = kinds[0]
	}

	ref, err := catalog.ParseReference(singleKind, opts.Reference)
	if err != nil {
		w.Errorf("invalid reference %q: %v", opts.Reference, err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	version := ""
	if ref.Version != nil {
		version = ref.Version.String()
	}
	verboseRefInfo(w, ref.Name, string(ref.Kind), version)

	catalogURL, err := catalog.ResolveCatalogURL(ctx, opts.Catalog)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	registry, repository := catalog.ParseCatalogURL(catalogURL)
	if registry == "" {
		err = fmt.Errorf("invalid catalog URL: %s", catalogURL)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	credStore, err := catalog.NewCredentialStoreFromContext(ctx, *lgr)
	if err != nil {
		lgr.V(1).Info("failed to create credential store, using anonymous auth", "error", err.Error())
	}

	authHandler := resolveAuthHandler(ctx, registry, opts.Catalog)
	authScope := resolveAuthScope(ctx, registry, opts.Catalog)

	verboseRemoteInfo(ctx, w, registry, repository, authHandlerName(authHandler), authScope)

	displayName := catalog.ResolveCatalogDisplayName(ctx, opts.Catalog)
	remoteCatalog, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
		Name:            displayName,
		Registry:        registry,
		Repository:      repository,
		CredentialStore: credStore,
		AuthHandler:     authHandler,
		AuthScope:       authScope,
		Insecure:        resolveCatalogInsecure(ctx, registry, opts.Catalog, opts.Insecure),
		Logger:          *lgr,
	})
	if err != nil {
		w.Errorf("failed to create remote catalog: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	probeKinds := effectiveInspectKinds(kinds)
	if opts.VersionConstraint != "" {
		resolved, constraintErr := resolveInspectRemoteConstraint(ctx, w, remoteCatalog, registry, opts.Reference, ref, probeKinds, opts.VersionConstraint, opts.PreRelease)
		if constraintErr != nil {
			return constraintErr
		}
		ref = resolved
	}

	info, err := resolveInspectRemote(
		ctx,
		w,
		remoteCatalog,
		registry,
		fmt.Sprintf("artifact %q not found in remote catalog %q", opts.Reference, opts.Catalog),
		opts.Reference,
		ref,
		probeKinds,
		false,
	)
	if err != nil {
		return err
	}

	return writeInspectDetail(info, outputOpts)
}

func resolveInspectRemote(
	ctx context.Context,
	w *writer.Writer,
	remoteCatalog *catalog.RemoteCatalog,
	registry, notFoundMsg, rawRef string,
	ref catalog.Reference,
	probeKinds []catalog.ArtifactKind,
	allowKindlessFallback bool,
) (catalog.ArtifactInfo, error) {
	info, err := catalog.ResolveCatalogKinds(ctx, remoteCatalog, ref, probeKinds)
	if err == nil {
		return info, nil
	}

	var ambKind *catalog.AmbiguousKindError
	if errors.As(err, &ambKind) {
		ambErr := fmt.Errorf("artifact %q matches multiple kinds (%s); specify --kind", rawRef, joinKinds(ambKind.Kinds))
		w.Errorf("%v", ambErr)
		return catalog.ArtifactInfo{}, exitcode.WithCode(ambErr, exitcode.InvalidInput)
	}
	if !catalog.IsNotFound(err) {
		w.Errorf("failed to resolve artifact: %v", err)
		hintOnCatalogAuthError(ctx, w, registry, remoteCatalog.Name(), remoteCatalog.AuthHandlerName(), err)
		return catalog.ArtifactInfo{}, exitcode.WithCode(err, exitcode.CatalogError)
	}

	if allowKindlessFallback && ref.Kind == "" {
		fallbackInfo, fallbackErr := remoteCatalog.Resolve(ctx, ref)
		if fallbackErr == nil {
			return fallbackInfo, nil
		}
		if !catalog.IsNotFound(fallbackErr) {
			w.Errorf("failed to resolve artifact: %v", fallbackErr)
			hintOnCatalogAuthError(ctx, w, registry, remoteCatalog.Name(), remoteCatalog.AuthHandlerName(), fallbackErr)
			return catalog.ArtifactInfo{}, exitcode.WithCode(fallbackErr, exitcode.CatalogError)
		}
		err = fallbackErr
	}

	w.Errorf("%s", notFoundMsg)
	return catalog.ArtifactInfo{}, exitcode.WithCode(err, exitcode.FileNotFound)
}

func resolveInspectRemoteConstraint(
	ctx context.Context,
	w *writer.Writer,
	remoteCatalog *catalog.RemoteCatalog,
	registry, rawRef string,
	ref catalog.Reference,
	probeKinds []catalog.ArtifactKind,
	constraint string,
	includePreRelease bool,
) (catalog.Reference, error) {
	kinds := probeKinds
	if ref.Kind != "" {
		kinds = []catalog.ArtifactKind{ref.Kind}
	}

	var matches []catalog.ArtifactInfo
	var matchedKinds []string
	for _, k := range kinds {
		artifacts, err := remoteCatalog.List(ctx, k, ref.Name)
		if err != nil {
			if catalog.IsNotFound(err) {
				continue
			}
			w.Errorf("failed to list versions: %v", err)
			hintOnCatalogAuthError(ctx, w, registry, remoteCatalog.Name(), remoteCatalog.AuthHandlerName(), err)
			return ref, exitcode.WithCode(err, exitcode.CatalogError)
		}

		filtered, filterErr := catversion.FilterArtifacts(artifacts, constraint, includePreRelease)
		if filterErr != nil {
			w.Errorf("%v", filterErr)
			return ref, exitcode.WithCode(filterErr, exitcode.InvalidInput)
		}
		if len(filtered) > 0 {
			matches = append(matches, filtered[0])
			matchedKinds = append(matchedKinds, string(k))
		}
	}

	if len(matches) == 0 {
		noMatchErr := fmt.Errorf("no versions of %q match constraint %q", ref.Name, constraint)
		w.Errorf("%v", noMatchErr)
		return ref, exitcode.WithCode(noMatchErr, exitcode.FileNotFound)
	}
	if len(matches) > 1 {
		ambErr := fmt.Errorf("artifact %q matches multiple kinds (%s); specify --kind", rawRef, strings.Join(matchedKinds, ", "))
		w.Errorf("%v", ambErr)
		return ref, exitcode.WithCode(ambErr, exitcode.InvalidInput)
	}

	w.Verbosef("Version constraint %q resolved to %s", constraint, matches[0].Reference.Version.Original())
	return matches[0].Reference, nil
}

// writeInspectDetail formats and writes artifact inspect output.
func writeInspectDetail(info catalog.ArtifactInfo, outputOpts *kvx.OutputOptions) error {
	version := ""
	if info.Reference.Version != nil {
		version = info.Reference.Version.String()
	}

	detail := ArtifactDetail{
		Name:        info.Reference.Name,
		Version:     version,
		Kind:        string(info.Reference.Kind),
		Digest:      info.Digest,
		Size:        info.Size,
		CreatedAt:   info.CreatedAt.Format("2006-01-02 15:04:05"),
		Origin:      catalog.ArtifactOrigin(info),
		Catalog:     info.Catalog,
		Annotations: info.Annotations,
	}

	// Convert struct to map[string]any so CEL expressions can access fields.
	detailMapAny, err := kvx.StructToMap(detail)
	if err != nil {
		return fmt.Errorf("failed to normalize artifact detail: %w", err)
	}

	useCard := kvx.IsAutoFormat(outputOpts.Format) &&
		!outputOpts.Interactive &&
		outputOpts.Expression == "" &&
		outputOpts.Where == ""
	if useCard {
		cardOpts := *outputOpts
		cardOpts.DisplaySchemaJSON = catalogInspectSchema
		cardOpts.ColumnHints = inspectDetailColumnHints()
		if m, ok := detailMapAny.(map[string]any); ok && len(info.Annotations) > 0 {
			m["annotations"] = sortedAnnotationRows(info.Annotations)
		}
		return cardOpts.Write(detailMapAny)
	}

	return outputOpts.Write(detailMapAny)
}

func sortedAnnotationRows(annotations map[string]string) []map[string]any {
	keys := make([]string, 0, len(annotations))
	for k := range annotations {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	rows := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		rows = append(rows, map[string]any{
			"key":   k,
			"value": annotations[k],
		})
	}
	return rows
}

// runInspectReferrers lists OCI referrers for a remote artifact.
func runInspectReferrers(ctx context.Context, opts *InspectOptions, outputOpts *kvx.OutputOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	kinds, err := parseKindSelectorFlag(ctx, opts.Kind)
	if err != nil {
		return err
	}

	if opts.PreRelease {
		preErr := fmt.Errorf("--pre-release cannot be used with --referrers")
		if w != nil {
			w.Errorf("%v", preErr)
		}
		return exitcode.WithCode(preErr, exitcode.InvalidInput)
	}

	if opts.Catalog == "" {
		w.Error("--catalog is required with --referrers (referrers are a remote registry feature)")
		return exitcode.Errorf("catalog required")
	}
	if strings.EqualFold(opts.Catalog, catalog.LocalCatalogName) {
		localErr := fmt.Errorf("--referrers cannot be used with the local catalog (referrers are a remote registry feature)")
		w.Errorf("%v", localErr)
		return exitcode.WithCode(localErr, exitcode.InvalidInput)
	}

	var singleKind catalog.ArtifactKind
	if len(kinds) == 1 {
		singleKind = kinds[0]
	}

	ref, err := catalog.ParseReference(singleKind, opts.Reference)
	if err != nil {
		w.Errorf("invalid reference %q: %v", opts.Reference, err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	catalogURL, err := catalog.ResolveCatalogURL(ctx, opts.Catalog)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	registry, repository := catalog.ParseCatalogURL(catalogURL)
	if registry == "" {
		err = fmt.Errorf("invalid catalog URL: %s", catalogURL)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	credStore, err := catalog.NewCredentialStoreFromContext(ctx, *lgr)
	if err != nil {
		lgr.V(1).Info("failed to create credential store, using anonymous auth", "error", err.Error())
	}

	authHandler := resolveAuthHandler(ctx, registry, opts.Catalog)
	authScope := resolveAuthScope(ctx, registry, opts.Catalog)

	remoteCatalog, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
		Name:            catalog.ResolveCatalogDisplayName(ctx, opts.Catalog),
		Registry:        registry,
		Repository:      repository,
		CredentialStore: credStore,
		AuthHandler:     authHandler,
		AuthScope:       authScope,
		Insecure:        resolveCatalogInsecure(ctx, registry, opts.Catalog, opts.Insecure),
		Logger:          *lgr,
	})
	if err != nil {
		w.Errorf("failed to create remote catalog: %v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	probeKinds := effectiveInspectKinds(kinds)
	if ref.Kind == "" || (!ref.HasVersion() && !ref.HasDigest()) {
		info, resolveErr := resolveInspectRemote(
			ctx,
			w,
			remoteCatalog,
			registry,
			fmt.Sprintf("artifact %q not found in remote catalog", opts.Reference),
			opts.Reference,
			ref,
			probeKinds,
			ref.Kind == "" && len(kinds) == 0,
		)
		if resolveErr != nil {
			return resolveErr
		}
		ref = info.Reference
	}

	referrers, err := remoteCatalog.Referrers(ctx, ref, opts.ArtifactType)
	if err != nil {
		if catalog.IsNotFound(err) {
			w.Errorf("artifact %q not found in remote catalog", opts.Reference)
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
		w.Errorf("failed to list referrers: %v", err)
		hintOnCatalogAuthError(ctx, w, registry, opts.Catalog, remoteCatalog.AuthHandlerName(), err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	referrerOpts := *outputOpts
	referrerOpts.DisplaySchemaJSON = referrersSchema
	referrerOpts.ColumnOrder = []string{"artifactType", "digest", "size"}
	referrerOpts.ColumnHints = referrersColumnHints()

	if len(referrers) == 0 {
		if kvx.IsQuietFormat(referrerOpts.Format) {
			return nil
		}
		if flags.ShouldUseKvx(&opts.KvxOutputFlags) {
			return referrerOpts.Write([]catalog.ReferrerInfo{})
		}
		w.Infof("No referrers found for %s", opts.Reference)
		return nil
	}

	return referrerOpts.Write(referrers)
}

func containsKind(kinds []catalog.ArtifactKind, target catalog.ArtifactKind) bool {
	for _, k := range kinds {
		if k == target {
			return true
		}
	}
	return false
}

func joinKinds(kinds []catalog.ArtifactKind) string {
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = k.String()
	}
	return strings.Join(names, ", ")
}
