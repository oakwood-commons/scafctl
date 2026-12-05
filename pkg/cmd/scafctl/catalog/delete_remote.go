// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	"strings"

	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

// remoteDeleter is the part of a remote catalog the delete flow needs.
type remoteDeleter interface {
	Delete(ctx context.Context, ref catalog.Reference) error
	RepositoryPath(ref catalog.Reference) string
}

// deleteFromRemoteCatalog opens the remote catalog resolved from --catalog and
// deletes the target from it.
func deleteFromRemoteCatalog(ctx context.Context, opts *DeleteOptions, build deleteReferenceBuild) error {
	w := writer.FromContext(ctx)

	remoteCatalog, err := newRemoteCatalog(ctx, opts.Catalog, opts.Insecure, build.Registry, build.Repository)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	return deleteFromRemote(ctx, opts, remoteCatalog, build, build.Registry, build.Repository)
}

// deleteFromRemote deletes build.Reference from the given remote catalog.
//
// Origin does not apply to remote artifacts, so the reference is deleted as
// given: the kind, name and exact version identify one artifact in the registry.
func deleteFromRemote(ctx context.Context, opts *DeleteOptions, remote remoteDeleter, build deleteReferenceBuild, registry, repository string) error {
	w := writer.FromContext(ctx)
	ref := build.Reference
	repoPath := remote.RepositoryPath(ref)

	kvxOpts := opts.kvxOptions(ctx)
	shouldKvx := cmdutil.ShouldUseKvx(kvxOpts)
	quiet := kvx.IsQuietFormat(kvxOpts.Format)

	// Remote existence is not checked in dry-run mode to avoid unnecessary
	// network requests.
	if opts.DryRun {
		if shouldKvx {
			out := DeleteOutput{
				Name:    ref.Name,
				Version: ref.VersionOrDigest(),
				Kind:    string(ref.Kind),
				Target:  repoPath,
				DryRun:  true,
				Deleted: false,
			}
			if wErr := cmdutil.WriteKvxResult(kvxOpts, out); wErr != nil {
				if w != nil {
					w.Errorf("%v", wErr)
				}
				return exitcode.WithCode(wErr, exitcode.GeneralError)
			}
			return nil
		}
		w.Infof("Would delete %s@%s from remote registry %s (remote existence not verified)", ref.Name, ref.VersionOrDigest(), repoPath)
		return nil
	}

	if !quiet {
		if shouldKvx {
			w.Stepf("Deleting %s@%s from remote registry %s...", ref.Name, ref.VersionOrDigest(), repoPath)
		} else {
			w.Infof("Deleting %s@%s from remote registry %s...", ref.Name, ref.VersionOrDigest(), repoPath)
		}
	}

	if err := remote.Delete(ctx, ref); err != nil {
		if catalog.IsNotFound(err) {
			w.Errorf("artifact %q not found in remote registry", opts.Reference)
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
		// Some registries do not support DELETE via the API.
		errStr := err.Error()
		if strings.Contains(errStr, "405") || strings.Contains(errStr, "unsupported") {
			w.Errorf("registry does not support deletion via API")
			errWriter := w
			if shouldKvx && w != nil {
				errWriter = w.Clone(writer.WithHumanToStderr())
			}
			errWriter.Infof("For GitHub (ghcr.io), delete packages at: https://github.com/orgs/%s/packages", repository)
			return exitcode.WithCode(err, exitcode.CatalogError)
		}
		var handlerName string
		if rc, ok := remote.(*catalog.RemoteCatalog); ok {
			handlerName = rc.AuthHandlerName()
		}
		w.Errorf("failed to delete artifact: %v", err)
		hintOnCatalogAuthError(ctx, w, registry, opts.Catalog, handlerName, err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	if shouldKvx {
		out := DeleteOutput{
			Name:    ref.Name,
			Version: ref.VersionOrDigest(),
			Kind:    string(ref.Kind),
			Target:  repoPath,
			Deleted: true,
		}
		if wErr := cmdutil.WriteKvxResult(kvxOpts, out); wErr != nil {
			if w != nil {
				w.Errorf("%v", wErr)
			}
			return exitcode.WithCode(wErr, exitcode.GeneralError)
		}
		return nil
	}

	w.Successf("Deleted %s@%s from remote registry %s", ref.Name, ref.VersionOrDigest(), repoPath)
	return nil
}
