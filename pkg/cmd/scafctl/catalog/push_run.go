// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/sbom"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal/format"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	ocispec "github.com/opencontainers/image-spec/specs-go/v1"
)

// pushKindOptions holds the options of the push commands: the root command
// (full remote reference, or short reference with --catalog) and the
// `catalog push <kind>` subcommands. It extends PushOptions with --origin.
type pushKindOptions struct {
	PushOptions
	Origin string // Select the local artifact by origin: "built" or a registry URL (--origin)
}

// runPushResolvedBuiltReference opens the local catalog and pushes the parsed
// request.
func runPushResolvedBuiltReference(ctx context.Context, opts *pushKindOptions, build pushReferenceBuild) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	localCatalog, err := catalog.NewLocalCatalog(*lgr)
	if err != nil {
		err = fmt.Errorf("failed to open local catalog: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	info, err := resolvePushSource(ctx, opts, localCatalog, build)
	if err != nil {
		return err
	}
	ref := info.Reference

	if opts.DryRun {
		return writePushDryRun(ctx, w, opts, ref, build)
	}

	catalogIdentity := opts.Catalog
	if catalogIdentity == "" {
		catalogIdentity = build.CatalogName
	}
	remoteCatalog, err := newRemoteCatalog(ctx, catalogIdentity, opts.Insecure, build.Registry, build.Repository)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	return pushToRemote(ctx, opts, localCatalog, remoteCatalog, ref, build)
}

// resolvePushSource finds the local artifact to push. A reference with a
// version and an origin is a direct lookup. Otherwise the catalog searches, and
// a name and version held under several origins is reported with a command that
// selects each one, instead of guessing.
func resolvePushSource(ctx context.Context, opts *pushKindOptions, localCatalog *catalog.LocalCatalog, build pushReferenceBuild) (catalog.ArtifactInfo, error) {
	w := writer.FromContext(ctx)

	var (
		info catalog.ArtifactInfo
		err  error
	)
	if build.Reference.Kind == "" {
		kinds, _ := catalog.ExpandKindSelector(opts.Kind)
		info, err = localCatalog.ResolveKinds(ctx, build.Reference, kinds)
	} else {
		info, err = localCatalog.Resolve(ctx, build.Reference)
	}
	if err == nil {
		return info, nil
	}

	var ambiguousKind *catalog.AmbiguousKindError
	var ambiguous *catalog.AmbiguousArtifactError
	switch {
	case errors.As(err, &ambiguousKind):
		hint := kindDisambiguationHint(opts, ambiguousKind)
		err = fmt.Errorf("%w; %s", err, hint)
		w.Errorf("%v", err)
		return catalog.ArtifactInfo{}, exitcode.WithCode(err, exitcode.InvalidInput)
	case errors.As(err, &ambiguous):
		w.Errorf("%v\n%s", err, originHint(ambiguous))
		return catalog.ArtifactInfo{}, exitcode.WithCode(err, exitcode.InvalidInput)
	case catalog.IsNotFound(err):
		w.Errorf("artifact %q not found in local catalog", opts.Reference)
		return catalog.ArtifactInfo{}, exitcode.WithCode(err, exitcode.FileNotFound)
	case errors.Is(err, catalog.ErrInvalidQuery):
		w.Errorf("%v", err)
		return catalog.ArtifactInfo{}, exitcode.WithCode(err, exitcode.InvalidInput)
	default:
		err = fmt.Errorf("failed to resolve artifact: %w", err)
		w.Errorf("%v", err)
		return catalog.ArtifactInfo{}, exitcode.WithCode(err, exitcode.CatalogError)
	}
}

func kindDisambiguationHint(opts *pushKindOptions, amb *catalog.AmbiguousKindError) string {
	kinds := make([]string, len(amb.Kinds))
	for i, k := range amb.Kinds {
		kinds[i] = catalogKindName(k)
	}
	hint := fmt.Sprintf("specify --kind <%s> or use: %s catalog push <%s> %s",
		strings.Join(kinds, "|"),
		cliBinaryName(opts.CliParams),
		strings.Join(kinds, "|"),
		quoteIfNeeded(opts.Reference))
	if opts.Catalog != "" {
		hint += " --catalog " + quoteIfNeeded(opts.Catalog)
	}
	return hint
}

// pushSourceLabel names where the local copy came from.
func pushSourceLabel(ref catalog.Reference) string {
	if ref.Remote != "" {
		return ref.Remote
	}
	return catalog.SourceBuiltKeyword
}

func writePushDryRun(ctx context.Context, w *writer.Writer, opts *pushKindOptions, ref catalog.Reference, build pushReferenceBuild) error {
	target := build.remoteRef(ref)
	dest := fmt.Sprintf("%s/%s/%s", catalog.CanonicalRemoteCatalogID(build.Registry, build.Repository), ref.Kind.Plural(), target.Name)

	kvxOpts := opts.kvxOptions(ctx)
	if cmdutil.ShouldUseKvx(kvxOpts) {
		out := PushOutput{
			Name:    target.Name,
			Version: target.VersionOrDigest(),
			Kind:    string(ref.Kind),
			Origin:  pushSourceLabel(ref),
			Target:  dest,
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

	w.Infof("Would push %s@%s (origin: %s) to %s", ref.Name, ref.VersionOrDigest(), pushSourceLabel(ref), dest)
	if opts.TargetName != "" {
		w.Sublinef("--as: would publish as %s@%s", target.Name, target.VersionOrDigest())
	}
	if opts.Force {
		w.Subline("--force: would overwrite if exists")
	}
	if opts.Latest {
		w.Subline("--latest: would tag as \"latest\"")
	}
	return nil
}

// pushToRemote copies the resolved local artifact to the destination, then
// attaches the SBOM and applies the latest tag when requested.
func pushToRemote(ctx context.Context, opts *pushKindOptions, localCatalog *catalog.LocalCatalog, remoteCatalog *catalog.RemoteCatalog, ref catalog.Reference, build pushReferenceBuild) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	kvxOpts := opts.kvxOptions(ctx)
	shouldKvx := cmdutil.ShouldUseKvx(kvxOpts)
	quiet := kvx.IsQuietFormat(kvxOpts.Format)

	remoteRef := build.remoteRef(ref)
	copyOpts := catalog.CopyOptions{
		TargetName: opts.TargetName,
		Force:      opts.Force,
		OnProgress: func(desc ocispec.Descriptor) {
			lgr.V(1).Info("copying blob",
				"digest", desc.Digest.String(),
				"size", desc.Size)
		},
	}

	repoPath := remoteCatalog.RepositoryPath(remoteRef)
	if !quiet {
		w.Stepf("Pushing %s@%s (origin: %s) to %s...", ref.Name, ref.VersionOrDigest(), pushSourceLabel(ref), repoPath)
	}

	result, err := remoteCatalog.CopyFromLocal(ctx, ref, localCatalog, copyOpts)
	if err != nil {
		if catalog.IsExists(err) {
			w.Errorf("artifact already exists in remote (use --force to overwrite)")
			return exitcode.WithCode(err, exitcode.CatalogError)
		}
		err = fmt.Errorf("failed to push artifact: %w", err)
		w.Errorf("%v", err)
		hintOnCatalogAuthError(ctx, w, build.Registry, opts.Catalog, remoteCatalog.AuthHandlerName(), err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	if !shouldKvx {
		w.Successf("Pushed %s@%s (%s)",
			remoteRef.Name,
			remoteRef.VersionOrDigest(),
			format.Bytes(result.Size))
	}

	// Auto-generate and attach SBOM for solutions (unless --no-sbom)
	var sbomDigest string
	if shouldAttachSBOM(ref.Kind, opts.NoSBOM) {
		var sbomErr error
		sbomDigest, sbomErr = attachSBOMAs(ctx, opts, localCatalog, remoteCatalog, ref, remoteRef, shouldKvx, quiet)
		if sbomErr != nil && !quiet {
			w.Warningf("SBOM attachment failed: %v", sbomErr)
			// Non-fatal: the push itself succeeded
		}
	}

	// Tag as "latest" in the remote registry if requested.
	var latestTagged bool
	if opts.Latest {
		if !quiet {
			w.Stepf("Tagging %s@%s as \"latest\"...", remoteRef.Name, remoteRef.VersionOrDigest())
		}
		_, tagErr := remoteCatalog.Tag(ctx, remoteRef, "latest")
		if tagErr != nil {
			if !quiet {
				w.Warningf("failed to tag as latest: %v", tagErr)
			}
			// Non-fatal: the push itself succeeded
		} else {
			latestTagged = true
			if !shouldKvx {
				w.Successf("Tagged %s@%s as \"latest\"", remoteRef.Name, remoteRef.VersionOrDigest())
			}
		}
	}

	if shouldKvx {
		out := PushOutput{
			Name:         remoteRef.Name,
			Version:      remoteRef.VersionOrDigest(),
			Kind:         string(ref.Kind),
			Origin:       pushSourceLabel(ref),
			Target:       repoPath,
			Digest:       result.Digest,
			Size:         result.Size,
			SBOMDigest:   sbomDigest,
			LatestTagged: latestTagged,
		}
		if writeErr := cmdutil.WriteKvxResult(kvxOpts, out); writeErr != nil {
			if w != nil {
				w.Errorf("%v", writeErr)
			}
			return exitcode.WithCode(writeErr, exitcode.GeneralError)
		}
	}

	return nil
}

// attachSBOMAs generates an SPDX SBOM from the local solution content and
// attaches it as a referrer to the pushed remote artifact. ref locates the
// content in the local catalog; remoteRef is the artifact's name in the
// destination, which differs from ref when --as renames it.
func attachSBOMAs(ctx context.Context, opts *pushKindOptions, localCatalog *catalog.LocalCatalog, remoteCatalog *catalog.RemoteCatalog, ref, remoteRef catalog.Reference, shouldKvx, quiet bool) (string, error) {
	w := writer.FromContext(ctx)

	contentData, _, err := localCatalog.Fetch(ctx, ref)
	if err != nil {
		return "", fmt.Errorf("failed to fetch local content for SBOM: %w", err)
	}

	var sol solution.Solution
	if err := sol.UnmarshalFromBytes(contentData); err != nil {
		return "", fmt.Errorf("failed to parse solution for SBOM: %w", err)
	}

	sbomData, err := sbom.Generate(&sol, sbom.GenerateOptions{
		BinaryName: cliBinaryName(opts.CliParams),
	})
	if err != nil {
		return "", fmt.Errorf("failed to generate SBOM: %w", err)
	}

	if !quiet {
		w.Stepf("Attaching SBOM to %s@%s...", remoteRef.Name, remoteRef.VersionOrDigest())
	}

	desc, err := remoteCatalog.Attach(ctx, remoteRef, sbom.MediaType, sbomData, map[string]string{
		"org.opencontainers.image.title": fmt.Sprintf("%s-%s.spdx.json", remoteRef.Name, remoteRef.VersionOrDigest()),
	})
	if err != nil {
		return "", fmt.Errorf("failed to attach SBOM: %w", err)
	}

	if !shouldKvx {
		w.Successf("SBOM attached (%s)", desc.Digest.String())
	}
	return desc.Digest.String(), nil
}
