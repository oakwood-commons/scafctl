// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/go-logr/logr"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	catversion "github.com/oakwood-commons/scafctl/pkg/catalog/version"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/bundler"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/format"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
	"github.com/spf13/cobra"
)

// PullOutput represents the structured output of a pull operation.
type PullOutput struct {
	Name    string `json:"name" yaml:"name" doc:"Local artifact name" maxLength:"255" example:"my-solution"`
	Version string `json:"version,omitempty" yaml:"version,omitempty" doc:"Artifact version or digest" maxLength:"128" example:"1.0.0"`
	Kind    string `json:"kind" yaml:"kind" doc:"Artifact kind" maxLength:"32" example:"solution"`
	Digest  string `json:"digest,omitempty" yaml:"digest,omitempty" doc:"Artifact manifest digest" maxLength:"128" example:"sha256:abcdef0123456789"`
	Size    int64  `json:"size,omitempty" yaml:"size,omitempty" doc:"Artifact size in bytes" maximum:"10737418240" example:"4096"`
	Source  string `json:"source" yaml:"source" doc:"Remote repository path" maxLength:"1024" example:"ghcr.io/myorg/solutions/my-solution"`
	DryRun  bool   `json:"dryRun,omitempty" yaml:"dryRun,omitempty" doc:"Whether this was a dry run"`
}

// PullOptions holds options for the pull command.
type PullOptions struct {
	Reference         string // Artifact reference (short name[@version] or full remote OCI ref)
	Catalog           string // Source catalog (URL or config name, --catalog)
	TargetName        string // Optional local name (--as)
	Kind              string // Artifact kind override (--kind/-k)
	VersionConstraint string // Semver version constraint (--version)
	Force             bool   // Overwrite existing (--force)
	DryRun            bool   // Show what would be pulled without pulling (--dry-run)
	Insecure          bool   // Allow HTTP (--insecure)
	NoCache           bool   // Deprecated no-op; catalog pull always fetches from the remote registry (--no-cache)
	Strict            bool   // Fail if the pulled bundle is incomplete (--strict)
	NoVerify          bool   // Skip pulled-bundle completeness verification (--no-verify)
	CliParams         *settings.Run
	IOStreams         *terminal.IOStreams
	flags.KvxOutputFlags
}

func (o *PullOptions) kvxOptions(ctx context.Context) *kvx.OutputOptions {
	appName := o.AppName
	if appName == "" {
		appName = cliBinaryName(o.CliParams) + " catalog pull"
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	return flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
	)
}

// CommandPull creates the pull command.
func CommandPull(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	bin := cliBinaryName(cliParams)
	options := &PullOptions{
		CliParams:      cliParams,
		IOStreams:      ioStreams,
		KvxOutputFlags: flags.KvxOutputFlags{AppName: bin + " catalog pull"},
	}

	cmd := &cobra.Command{
		Use:   "pull <reference>",
		Short: "Pull an artifact from a remote registry",
		Long: heredoc.Docf(`
			Pull a catalog artifact from a remote OCI registry to the local catalog.

			Accepts either a full remote OCI reference or a short reference
			(<name[@version]>). When pulling a short reference without --catalog
			(-c), resolves across the configured default catalog and official
			catalog fallback. When --kind (-k) is omitted on a short reference,
			the artifact kind is detected automatically if unique; pass --kind
			(or use the kind subcommands) to disambiguate dual-kind artifacts:
			  - %[1]s catalog pull solution <name[@version]>
			  - %[1]s catalog pull provider <name[@version]>
			  - %[1]s catalog pull auth-handler <name[@version]>

			When using --as, the target must be a concrete name@version.
			Bare names, the latest alias, and digest pins are rejected.

			If no version is specified, the latest version is pulled.

			Examples:
			  # Pull a short reference from the default/official catalog chain
			  %[1]s catalog pull my-solution@1.0.0

			  # Pull a provider plugin from a specific catalog
			  %[1]s catalog pull github -k provider -c official

			  # Pull using a full remote reference
			  %[1]s catalog pull ghcr.io/myorg/solutions/my-solution@1.0.0

			  # Pull with a different local name
			  %[1]s catalog pull ghcr.io/myorg/solutions/my-solution@1.0.0 --as local-solution@1.0.0

			  # Force overwrite existing
			  %[1]s catalog pull ghcr.io/myorg/solutions/my-solution@1.0.0 --force
		`, bin),
		Args:         rootArgs("pull", bin, cobra.ExactArgs(1)),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if err := reportUnknownKind(cmd, "pull", bin, args); err != nil {
				return err
			}
			options.Reference = args[0]
			options.FormatExplicit = cmd.Flags().Changed("output")
			options.AppName = cliBinaryName(cliParams) + " catalog pull"
			return runPull(cmd.Context(), options)
		},
	}

	cmd.PersistentFlags().StringVar(&options.TargetName, "as", "", "Store with a different local name@version")
	cmd.PersistentFlags().StringVar(&options.VersionConstraint, "version", "", "Semver version constraint (e.g., ^1.0.0, ~2.1, >=1.0 <3.0)")
	cmd.PersistentFlags().BoolVar(&options.Force, "force", false, "Overwrite existing local artifact")
	cmd.PersistentFlags().BoolVar(&options.DryRun, "dry-run", false, "Show what would be pulled without actually pulling")
	cmd.PersistentFlags().BoolVar(&options.Insecure, "insecure", false, "Allow insecure HTTP connections")
	cmd.PersistentFlags().BoolVar(&options.NoCache, "no-cache", false, "Deprecated: catalog pull always fetches directly from the remote registry")
	_ = cmd.PersistentFlags().MarkDeprecated("no-cache", "catalog pull always fetches directly from the remote registry")
	cmd.Flags().StringVarP(&options.Catalog, "catalog", "c", "", catalogFlagUsage)
	cmd.Flags().StringVarP(&options.Kind, "kind", "k", "", "Artifact kind (solution, provider, auth-handler, or 'plugin')")
	cmd.Flags().BoolVar(&options.Strict, "strict", false, "Fail if the pulled bundle is incomplete")
	cmd.Flags().BoolVar(&options.NoVerify, "no-verify", false, "Skip pulled-bundle completeness verification")
	flags.AddKvxOutputFlagsToStruct(cmd, &options.KvxOutputFlags)
	addPullKindCommands(cmd, cliParams, ioStreams, options)

	return cmd
}

func runPull(ctx context.Context, opts *PullOptions) error {
	w := writer.FromContext(ctx)

	if err := flags.ValidateKvxOutputFormat(opts.Output); err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if err := validatePullInternal(opts); err != nil {
		w.Errorf("validation failed for pull %q: %v", opts.Reference, err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if looksLikeRemoteReference(opts.Reference) {
		built, err := buildPullRemoteReference(ctx, opts)
		if err != nil {
			w.Errorf("failed to build pull reference for %q: %v", opts.Reference, err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		return runPullResolvedBuiltReference(ctx, opts, built)
	}

	if opts.Catalog != "" {
		built, err := newPullReferenceBuilder(ctx, opts).
			parseShortReference().
			resolveCatalogLocation().
			Build()
		if err != nil {
			w.Errorf("failed to build pull reference for %q: %v", opts.Reference, err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		}
		verboseRefInfo(w, built.Reference.Name, string(built.Reference.Kind), built.Tag)
		return runPullResolvedBuiltReference(ctx, opts, built)
	}

	return runPullShortChain(ctx, opts)
}

func runPullShortChain(ctx context.Context, opts *PullOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	kinds, _ := catalog.ExpandKindSelector(opts.Kind)
	probeKinds := effectiveInspectKinds(kinds)

	baseBuild, err := newPullReferenceBuilder(ctx, opts).parseShortReference().Build()
	if err != nil {
		w.Errorf("failed to build pull reference for %q: %v", opts.Reference, err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	cfg := appconfig.FromContext(ctx)
	candidates := catalog.DefaultListCatalogs(cfg)
	if len(candidates) == 0 {
		noCatErr := fmt.Errorf("no --catalog specified and no remote catalogs configured")
		w.Errorf("%v", noCatErr)
		return exitcode.WithCode(noCatErr, exitcode.InvalidInput)
	}

	var (
		sawNotFound            bool
		sawConstraintNoVersion bool
		lastRemoteErr          error
	)

	for _, catCfg := range candidates {
		catKinds, serves := catalog.FilterCatalogKinds(catCfg, probeKinds)
		if !serves {
			w.Verbosef("Skipping remote catalog %q (configured artifactKinds do not include requested kind).", catCfg.Name)
			continue
		}

		registry, repository := catalog.ParseCatalogURL(catCfg.URL)
		if registry == "" {
			continue
		}

		catCtx := catalog.WithCredentialRejections(ctx)
		remoteCatalog, rcErr := newRemoteCatalog(catCtx, catCfg.Name, opts.Insecure || catCfg.Insecure, registry, repository)
		if rcErr != nil {
			lastRemoteErr = rcErr
			lgr.V(1).Info("failed to create remote catalog during pull chain", "catalog", catCfg.Name, "error", rcErr)
			continue
		}

		resolvedRef, resolveErr := resolvePullFetchReferenceKinds(catCtx, opts, remoteCatalog, baseBuild.Reference, catKinds)
		if resolveErr != nil {
			var ambKind *catalog.AmbiguousKindError
			if errors.As(resolveErr, &ambKind) {
				ambErr := fmt.Errorf("artifact %q matches multiple kinds (%s) in catalog %q; specify --kind",
					opts.Reference, joinKinds(ambKind.Kinds), catCfg.Name)
				w.Errorf("%v", ambErr)
				return exitcode.WithCode(ambErr, exitcode.InvalidInput)
			}
			if errors.Is(resolveErr, errNoMatchingPullVersion) {
				sawConstraintNoVersion = true
				sawNotFound = true
				continue
			}
			if catalog.IsNotFound(resolveErr) {
				sawNotFound = true
				continue
			}
			lastRemoteErr = resolveErr
			lgr.V(1).Info("remote catalog failed during pull chain, trying next fallback",
				"catalog", catCfg.Name, "error", resolveErr)
			continue
		}

		resolvedRef.Remote = catalog.CanonicalRemoteCatalogID(registry, repository)
		if opts.DryRun {
			return writePullDryRun(catCtx, w, opts, resolvedRef, registry, repository)
		}

		localCatalog, lcErr := catalog.NewLocalCatalog(*lgr)
		if lcErr != nil {
			lcErr = fmt.Errorf("failed to open local catalog: %w", lcErr)
			w.Errorf("%v", lcErr)
			return exitcode.WithCode(lcErr, exitcode.CatalogError)
		}

		copyOpts := newPullCopyOptions(lgr, opts)
		repoPath := remoteCatalog.RepositoryPath(resolvedRef)
		kvxOpts := opts.kvxOptions(catCtx)
		if !kvx.IsQuietFormat(kvxOpts.Format) {
			if cmdutil.ShouldUseKvx(kvxOpts) {
				w.Stepf("Pulling %s@%s from %s...", resolvedRef.Name, resolvedRef.VersionOrDigest(), repoPath)
			} else {
				w.Infof("Pulling %s@%s from %s...", resolvedRef.Name, resolvedRef.VersionOrDigest(), repoPath)
			}
		}

		result, copyErr := remoteCatalog.CopyToLocal(catCtx, resolvedRef, localCatalog, copyOpts)
		if copyErr != nil {
			return handlePullCopyError(w, copyErr)
		}
		return postPull(catCtx, opts, resolvedRef, result, localCatalog, remoteCatalog)
	}

	if sawConstraintNoVersion {
		w.Errorf("no versions of %q match constraint %q", baseBuild.Reference.Name, opts.VersionConstraint)
		return exitcode.WithCode(errNoMatchingPullVersion, exitcode.FileNotFound)
	}

	if !sawNotFound && lastRemoteErr != nil {
		err = fmt.Errorf("failed to resolve artifact: %w", lastRemoteErr)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	notFound := &catalog.ArtifactNotFoundError{Reference: baseBuild.Reference}
	w.Errorf("artifact %q not found in remote registry", opts.Reference)
	return exitcode.WithCode(notFound, exitcode.FileNotFound)
}

func buildPullRemoteReference(ctx context.Context, opts *PullOptions) (pullReferenceBuild, error) {
	w := writer.FromContext(ctx)
	w.Verbose("Pulling from full OCI reference")

	build, err := newPullReferenceBuilder(ctx, opts).
		parseRemoteReference().
		Build()
	if err != nil {
		return pullReferenceBuild{}, err
	}

	verboseRefInfo(w, build.Reference.Name, string(build.Reference.Kind), build.Tag)

	return build, nil
}

func runPullResolvedBuiltReference(ctx context.Context, opts *PullOptions, build pullReferenceBuild) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)
	ref := build.Reference
	registry := build.Registry
	repository := build.Repository
	// Scope credential-rejection tracking to this pull (see postPull).
	ctx = catalog.WithCredentialRejections(ctx)

	remoteCatalog, err := newPullRemoteCatalog(ctx, opts, registry, repository)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	kinds, _ := catalog.ExpandKindSelector(opts.Kind)
	allowKindlessFallback := looksLikeRemoteReference(opts.Reference) && ref.Kind == "" && len(kinds) == 0
	probeKinds := effectiveInspectKinds(kinds)
	if cfg := appconfig.FromContext(ctx); cfg != nil && opts.Catalog != "" {
		if catCfg, ok := cfg.GetCatalog(opts.Catalog); ok {
			var serves bool
			probeKinds, serves = catalog.FilterCatalogKinds(*catCfg, probeKinds)
			if !serves {
				notFound := &catalog.ArtifactNotFoundError{Reference: ref, Catalog: opts.Catalog}
				w.Errorf("artifact %q not found in remote registry", opts.Reference)
				return exitcode.WithCode(notFound, exitcode.FileNotFound)
			}
		}
	}

	// Resolve the final concrete remote reference to fetch.
	resolvedRef, err := resolvePullFetchReferenceKinds(ctx, opts, remoteCatalog, ref, probeKinds)
	if err != nil && allowKindlessFallback && catalog.IsNotFound(err) {
		resolvedRef, err = resolvePullFetchReference(ctx, opts, remoteCatalog, ref)
	}
	if err != nil {
		var ambKind *catalog.AmbiguousKindError
		if errors.As(err, &ambKind) {
			ambErr := fmt.Errorf("artifact %q matches multiple kinds (%s); specify --kind", opts.Reference, joinKinds(ambKind.Kinds))
			w.Errorf("%v", ambErr)
			return exitcode.WithCode(ambErr, exitcode.InvalidInput)
		}
		if errors.Is(err, errNoMatchingPullVersion) {
			w.Errorf("no versions of %q match constraint %q", ref.Name, opts.VersionConstraint)
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
		if catalog.IsNotFound(err) {
			w.Errorf("artifact %q not found in remote registry", opts.Reference)
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
		err = fmt.Errorf("failed to resolve artifact: %w", err)
		w.Errorf("%v", err)
		hintOnCatalogAuthError(ctx, w, registry, opts.Catalog, remoteCatalog.AuthHandlerName(), err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}
	ref = resolvedRef

	// Dry-run mode: show what would be pulled and return
	if opts.DryRun {
		return writePullDryRun(ctx, w, opts, ref, registry, repository)
	}

	// Create local catalog
	localCatalog, err := catalog.NewLocalCatalog(*lgr)
	if err != nil {
		err = fmt.Errorf("failed to open local catalog: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	copyOpts := newPullCopyOptions(lgr, opts)

	if ref.Kind == "" {
		err = fmt.Errorf("artifact kind is required after pull reference resolution")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Pull from remote
	repoPath := remoteCatalog.RepositoryPath(ref)
	kvxOpts := opts.kvxOptions(ctx)
	if !kvx.IsQuietFormat(kvxOpts.Format) {
		if cmdutil.ShouldUseKvx(kvxOpts) {
			w.Stepf("Pulling %s@%s from %s...", ref.Name, ref.VersionOrDigest(), repoPath)
		} else {
			w.Infof("Pulling %s@%s from %s...", ref.Name, ref.VersionOrDigest(), repoPath)
		}
	}

	result, err := remoteCatalog.CopyToLocal(ctx, ref, localCatalog, copyOpts)
	if err != nil {
		return handlePullCopyError(w, err)
	}

	return postPull(ctx, opts, ref, result, localCatalog, remoteCatalog)
}

var errNoMatchingPullVersion = errors.New("no matching version")

func resolvePullFetchReferenceKinds(
	ctx context.Context,
	opts *PullOptions,
	remoteCatalog catalog.Catalog,
	ref catalog.Reference,
	probeKinds []catalog.ArtifactKind,
) (catalog.Reference, error) {
	if opts.VersionConstraint == "" {
		if ref.Kind != "" {
			return resolvePullFetchReference(ctx, opts, remoteCatalog, ref)
		}
		if len(probeKinds) == 1 {
			candidate := ref
			candidate.Kind = probeKinds[0]
			return resolvePullFetchReference(ctx, opts, remoteCatalog, candidate)
		}
	} else if ref.Kind != "" {
		probeKinds = []catalog.ArtifactKind{ref.Kind}
	}

	if opts.VersionConstraint != "" {
		w := writer.FromContext(ctx)
		var matches []catalog.ArtifactInfo
		var matchedKinds []catalog.ArtifactKind
		var sawAnyVersions bool
		for _, k := range probeKinds {
			artifacts, err := remoteCatalog.List(ctx, k, ref.Name)
			if err != nil {
				if catalog.IsNotFound(err) {
					continue
				}
				return catalog.Reference{}, err
			}
			if len(artifacts) > 0 {
				sawAnyVersions = true
			}
			filtered, filterErr := catversion.FilterArtifacts(artifacts, opts.VersionConstraint, false)
			if filterErr != nil {
				return catalog.Reference{}, filterErr
			}
			if len(filtered) > 0 {
				matches = append(matches, filtered[0])
				matchedKinds = append(matchedKinds, k)
			}
		}
		if len(matches) == 0 {
			if sawAnyVersions {
				return catalog.Reference{}, errNoMatchingPullVersion
			}
			return catalog.Reference{}, &catalog.ArtifactNotFoundError{Reference: ref, Catalog: remoteCatalog.Name()}
		}
		if len(matches) > 1 {
			return catalog.Reference{}, &catalog.AmbiguousKindError{Reference: ref, Kinds: matchedKinds}
		}
		if w != nil {
			w.Verbosef("Version constraint %q resolved to %s", opts.VersionConstraint, matches[0].Reference.Version.Original())
		}
		info, err := remoteCatalog.Resolve(ctx, matches[0].Reference)
		if err != nil {
			return catalog.Reference{}, err
		}
		return info.Reference, nil
	}

	info, err := catalog.ResolveCatalogKinds(ctx, remoteCatalog, ref, probeKinds)
	if err != nil {
		return catalog.Reference{}, err
	}
	return info.Reference, nil
}

func newPullCopyOptions(lgr *logr.Logger, opts *PullOptions) catalog.CopyOptions {
	return catalog.CopyOptions{
		TargetName: opts.TargetName,
		Force:      opts.Force,
		OnProgress: func(desc ocispec.Descriptor) {
			lgr.V(1).Info("copying blob",
				"digest", desc.Digest.String(),
				"size", desc.Size)
		},
	}
}

func handlePullCopyError(w *writer.Writer, err error) error {
	if catalog.IsExists(err) {
		w.Errorf("artifact already exists locally (use --force to overwrite)")
		return exitcode.WithCode(err, exitcode.CatalogError)
	}
	err = fmt.Errorf("failed to pull artifact: %w", err)
	w.Errorf("%v", err)
	return exitcode.WithCode(err, exitcode.CatalogError)
}

func postPull(
	ctx context.Context,
	opts *PullOptions,
	ref catalog.Reference,
	result catalog.ArtifactInfo,
	localCatalog *catalog.LocalCatalog,
	remoteCatalog *catalog.RemoteCatalog,
) error {
	w := writer.FromContext(ctx)
	lgr := logger.FromContext(ctx)
	// The reference that was actually stored locally: with --as the artifact
	// lives under the renamed target (name and version), not the source ref.
	storedRef := result.Reference

	kvxOpts := opts.kvxOptions(ctx)
	shouldKvx := cmdutil.ShouldUseKvx(kvxOpts)
	quiet := kvx.IsQuietFormat(kvxOpts.Format)

	if !shouldKvx {
		w.Successf("Pulled %s@%s (%s)",
			storedRef.Name,
			storedRef.VersionOrDigest(),
			format.Bytes(result.Size))
	}

	if !quiet {
		warnStaleCredentials(ctx, w)
		verboseCredentialSource(w, remoteCatalog)
	}

	// === Pulled-bundle completeness verification (solution kind only) ===
	//
	// Verify against the FETCHED bundle reassembled by the local catalog's
	// FetchWithBundle (avoids a second network round-trip). Consumer policy is
	// warn-by-default; only --strict makes incompleteness fatal.
	if !opts.NoVerify && ref.Kind == catalog.ArtifactKindSolution {
		verifyWriter := w
		if shouldKvx && w != nil {
			if quiet {
				verifyWriter = w.Clone(writer.WithQuiet(), writer.WithHumanToStderr())
			} else {
				verifyWriter = w.Clone(writer.WithHumanToStderr())
			}
		}
		if verr := verifyPulledBundle(ctx, localCatalog, storedRef, opts, verifyWriter, lgr); verr != nil {
			return verr
		}
	}

	if shouldKvx {
		out := PullOutput{
			Name:    storedRef.Name,
			Version: storedRef.VersionOrDigest(),
			Kind:    string(storedRef.Kind),
			Digest:  result.Digest,
			Size:    result.Size,
			Source:  remoteCatalog.RepositoryPath(ref),
		}
		if err := cmdutil.WriteKvxResult(kvxOpts, out); err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
	}

	return nil
}

func writePullDryRun(ctx context.Context, w *writer.Writer, opts *PullOptions, ref catalog.Reference, registry, repository string) error {
	targetRef, err := catalog.ResolveLocalTarget(ref, opts.TargetName)
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	targetLabel := ref.Name
	if opts.TargetName != "" {
		targetLabel = opts.TargetName
	}
	var src string
	if repository != "" {
		src = fmt.Sprintf("%s/%s/%s/%s", registry, repository, ref.Kind.Plural(), ref.Name)
	} else {
		src = fmt.Sprintf("%s/%s/%s", registry, ref.Kind.Plural(), ref.Name)
	}

	kvxOpts := opts.kvxOptions(ctx)
	if cmdutil.ShouldUseKvx(kvxOpts) {
		out := PullOutput{
			Name:    targetRef.Name,
			Version: targetRef.VersionOrDigest(),
			Kind:    string(targetRef.Kind),
			Source:  src,
			DryRun:  true,
		}
		if err := cmdutil.WriteKvxResult(kvxOpts, out); err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		return nil
	}

	w.Infof("Would pull %s@%s from %s to local catalog as %s", ref.Name, ref.VersionOrDigest(), src, targetLabel)
	return nil
}

// verifyPulledBundle fetches the pulled bundle from the local catalog, verifies
// its completeness, renders the result, and enforces consumer policy:
// warn-by-default on incompleteness; only --strict makes it fatal.
func verifyPulledBundle(ctx context.Context, localCatalog catalog.Catalog, ref catalog.Reference, opts *PullOptions, w *writer.Writer, lgr *logr.Logger) error {
	content, bundleData, _, ferr := localCatalog.FetchWithBundle(ctx, ref)
	if ferr != nil {
		return failOrWarnPull(w, opts.Strict, fmt.Errorf("fetching pulled bundle for verification: %w", ferr))
	}

	var sol solution.Solution
	if err := sol.LoadFromBytes(content); err != nil {
		return failOrWarnPull(w, opts.Strict, fmt.Errorf("parsing pulled solution for verification: %w", err))
	}

	// Pass the (possibly empty) bundleData through to VerifyBundle: the empty
	// case is handled by verifyNoBundleCase, which surfaces warnings for local
	// files and unvendored catalog deps. Skipping it here would let --strict
	// wrongly succeed on a bundle-less-but-incomplete artifact.
	vr, err := bundler.VerifyBundle(ctx, &sol, bundleData, *lgr)
	if err != nil {
		return failOrWarnPull(w, opts.Strict, fmt.Errorf("verifying pulled bundle: %w", err))
	}

	// Consumer: in non-strict mode incompleteness is a warning (the pull still
	// succeeds), so render missing items as warnings rather than errors to avoid
	// contradicting the success result. Under --strict they render as errors.
	cmdutil.RenderVerifyResult(w, vr, !opts.Strict)

	warnMsg, failErr := pullVerifyDecision(vr, opts.Strict)
	if warnMsg != "" {
		w.Warningf("%s", warnMsg)
	}
	if failErr != nil {
		w.Errorf("%v", failErr)
	}
	return failErr
}

// failOrWarnPull applies the consumer fail-closed policy for infrastructure,
// parse, and verify errors. Under --strict these fail closed with a printed,
// exit-coded error; otherwise they warn and return nil so a transient infra
// hiccup does not break the pull.
func failOrWarnPull(w *writer.Writer, strict bool, err error) error {
	if strict {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	w.Warningf("%v (skipping verification; run with --strict to fail)", err)
	return nil
}

// pullVerifyDecision applies the consumer verification policy to a verify
// result. Consumer policy is warn-by-default: incompleteness only becomes fatal
// under --strict, and warnings become fatal only under --strict. It returns a
// warning message to emit (empty for none) and the error to fail the pull with
// (nil to continue). The two returns are mutually exclusive.
func pullVerifyDecision(vr *bundler.VerifyResult, strict bool) (warnMsg string, failErr error) {
	switch {
	case !vr.Passed() && strict:
		return "", exitcode.Errorf("pulled bundle is incomplete: %d error(s) (strict)", len(vr.Errors))
	case !vr.Passed():
		return fmt.Sprintf("pulled bundle is incomplete: %d error(s) -- run with --strict to fail", len(vr.Errors)), nil
	case len(vr.Warnings) > 0 && strict:
		return "", exitcode.Errorf("pulled bundle has %d warning(s) (strict)", len(vr.Warnings))
	}
	return "", nil
}

func validatePullInternal(opts *PullOptions) error {
	kinds, ok := catalog.ExpandKindSelector(opts.Kind)
	if !ok {
		return &catalog.InvalidReferenceError{
			Input:   opts.Kind,
			Message: fmt.Sprintf("invalid kind %q: must be 'solution', 'provider', 'auth-handler', or 'plugin'", opts.Kind),
		}
	}

	if err := validateVersionConstraint(opts.Reference, opts.VersionConstraint); err != nil {
		return err
	}

	if looksLikeRemoteReference(opts.Reference) {
		if opts.Catalog != "" {
			return ErrCatalogWithRemoteReference
		}

		remoteRef, err := catalog.ParseRemoteReference(opts.Reference)
		if err != nil {
			return fmt.Errorf("invalid reference: %w", err)
		}

		parsedRef, err := remoteRef.ToReference()
		if err != nil {
			return fmt.Errorf("invalid reference: %w", err)
		}

		if len(kinds) > 0 && parsedRef.Kind != "" && !containsKind(kinds, parsedRef.Kind) {
			return &catalog.InvalidReferenceError{
				Input:   opts.Reference,
				Message: fmt.Sprintf("--kind %q conflicts with artifact kind %q in remote reference", opts.Kind, parsedRef.Kind),
			}
		}

		if err := validateTargetName(parsedRef, opts.TargetName); err != nil {
			return err
		}
		return nil
	}

	if strings.EqualFold(opts.Catalog, catalog.LocalCatalogName) {
		return &catalog.InvalidReferenceError{
			Input:   opts.Catalog,
			Message: "cannot pull from the local catalog; specify a remote catalog or omit --catalog",
		}
	}

	var singleKind catalog.ArtifactKind
	if len(kinds) == 1 {
		singleKind = kinds[0]
	}
	parsedRef, err := catalog.ParseReference(singleKind, opts.Reference)
	if err != nil {
		return fmt.Errorf("invalid reference: %w", err)
	}

	if err := validateTargetName(parsedRef, opts.TargetName); err != nil {
		return err
	}

	return nil
}
