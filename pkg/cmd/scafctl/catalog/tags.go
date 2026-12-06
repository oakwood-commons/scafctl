// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package catalog

import (
	"context"
	_ "embed"
	"fmt"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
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

//go:embed tags_schema.json
var tagsSchemaJSON []byte

// tagsColumnHints controls table column display for catalog tags.
var tagsColumnHints = map[string]tui.ColumnHint{
	"tag":      {DisplayName: "Tag", MaxWidth: 24, Priority: 20, Required: true, Flex: true},
	"version":  {DisplayName: "Version", MaxWidth: 20, Priority: 14},
	"isSemver": {DisplayName: "Semver", MaxWidth: 8, Priority: 6},
}

// TagsOptions holds options for the tags command.
type TagsOptions struct {
	Reference string // Remote artifact reference
	Kind      string // Artifact kind override (--kind)
	Insecure  bool   // Allow HTTP (--insecure)
	CliParams *settings.Run
	IOStreams *terminal.IOStreams
	flags.KvxOutputFlags
}

// TagsListItem represents a tag in tags output.
type TagsListItem struct {
	Tag      string `json:"tag" yaml:"tag"`
	IsSemver bool   `json:"isSemver" yaml:"isSemver"`
	Version  string `json:"version" yaml:"version"`
}

// CommandTags creates the tags command.
func CommandTags(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	bin := cliBinaryName(cliParams)
	options := &TagsOptions{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}
	options.AppName = bin

	cmd := &cobra.Command{
		Use:   "tags <registry/repository[/kind]/name>",
		Short: "List tags for a remote artifact",
		Long: heredoc.Docf(`
			List all tags (versions and aliases) for an artifact in a remote OCI registry.

			The reference should include the full path to the artifact without a version:
			  <registry>/<repository>/<kind>/<name>

			The kind segment may be omitted for Docker-style repositories where the
			artifact lives directly under the repository path. Use --kind to specify
			the artifact kind when it is not part of the path.

			Returns both semver version tags and alias tags (e.g., "stable", "latest").

			Examples:
			  # List tags for a remote solution (kind in path)
			  %[1]s catalog tags ghcr.io/myorg/%[1]s/solutions/my-solution

			  # List tags for a Docker-style ref (kind omitted)
			  %[1]s catalog tags ghcr.io/myorg/my-solution

			  # List tags with explicit kind
			  %[1]s catalog tags ghcr.io/myorg/my-solution --kind solution

			  # Output as JSON
			  %[1]s catalog tags ghcr.io/myorg/%[1]s/solutions/my-solution -o json
		`, bin),
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			options.Reference = args[0]
			kvxOpts := flags.ToKvxOutputOptions(&options.KvxOutputFlags,
				kvx.WithIOStreams(ioStreams),
				kvx.WithOutputColumnOrder([]string{"tag", "version", "isSemver"}),
				kvx.WithOutputDisplaySchemaJSON(tagsSchemaJSON),
				kvx.WithOutputColumnHints(tagsColumnHints),
			)
			return runTags(cmd.Context(), options, kvxOpts)
		},
	}

	cmd.Flags().StringVarP(&options.Kind, "kind", "k", "", "Artifact kind override (solution, provider, auth-handler, or 'plugin')")
	cmd.Flags().BoolVar(&options.Insecure, "insecure", false, "Allow insecure HTTP connections")

	flags.AddKvxOutputFlagsToStruct(cmd, &options.KvxOutputFlags)

	return cmd
}

func runTags(ctx context.Context, opts *TagsOptions, outputOpts *kvx.OutputOptions) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	// Parse remote reference
	remoteRef, err := catalog.ParseRemoteReference(opts.Reference)
	if err != nil {
		w.Errorf("invalid reference: %v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	// Validate --kind early and fail closed when it conflicts with a kind segment in the path.
	kinds, err := parseKindSelectorFlag(ctx, opts.Kind)
	if err != nil {
		return err
	}
	if remoteRef.Kind != "" && len(kinds) > 0 && !containsKind(kinds, remoteRef.Kind) {
		conflictErr := fmt.Errorf("--kind %q conflicts with artifact kind %q in remote reference %q", opts.Kind, remoteRef.Kind, opts.Reference)
		w.Errorf("%v", conflictErr)
		return exitcode.WithCode(conflictErr, exitcode.InvalidInput)
	}

	refKind := remoteRef.Kind
	if len(kinds) == 1 && refKind == "" {
		refKind = kinds[0]
	}

	// Convert to reference (ignore version/tag from the input)
	ref := catalog.Reference{
		Kind: refKind,
		Name: remoteRef.Name,
	}

	// Create credential store
	credStore, err := catalog.NewCredentialStoreFromContext(ctx, *lgr)
	if err != nil {
		lgr.V(1).Info("failed to create credential store, using anonymous auth", "error", err.Error())
	}

	// Resolve auth provider
	authHandler := resolveAuthHandler(ctx, remoteRef.Registry, "")
	authScope := resolveAuthScope(ctx, remoteRef.Registry, "")

	// Create remote catalog
	remoteCatalog, err := catalog.NewRemoteCatalog(catalog.RemoteCatalogConfig{
		Name:            remoteRef.Registry,
		Registry:        remoteRef.Registry,
		Repository:      remoteRef.Repository,
		CredentialStore: credStore,
		AuthHandler:     authHandler,
		AuthScope:       authScope,
		Insecure:        resolveCatalogInsecure(ctx, remoteRef.Registry, "", opts.Insecure),
		Logger:          *lgr,
	})
	if err != nil {
		err = fmt.Errorf("failed to create remote catalog: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	// When a multi-kind selector (such as --kind plugin) is supplied without a
	// kind segment in the reference path, probe each candidate kind and fail
	// closed if more than one has tags.
	if ref.Kind == "" && len(kinds) > 1 {
		var (
			matchedKinds []catalog.ArtifactKind
			matchedTags  []catalog.TagInfo
			matchedPath  string
		)
		for _, k := range kinds {
			cand := catalog.Reference{Kind: k, Name: remoteRef.Name}
			candTags, listErr := remoteCatalog.ListTags(ctx, cand)
			if listErr != nil {
				if catalog.IsNotFound(listErr) || strings.Contains(listErr.Error(), "status code 404") {
					continue
				}
				w.Errorf("failed to list tags: %v", listErr)
				hintOnCatalogAuthError(ctx, w, remoteRef.Registry, catalog.CanonicalRemoteCatalogID(remoteRef.Registry, remoteRef.Repository), "", listErr)
				return exitcode.WithCode(listErr, exitcode.CatalogError)
			}
			if len(candTags) > 0 {
				matchedKinds = append(matchedKinds, k)
				matchedTags = candTags
				matchedPath = remoteCatalog.RepositoryPath(cand)
			}
		}
		if len(matchedKinds) > 1 {
			ambErr := fmt.Errorf("artifact %q matches multiple kinds (%s); specify --kind", opts.Reference, joinKinds(matchedKinds))
			w.Errorf("%v", ambErr)
			return exitcode.WithCode(ambErr, exitcode.InvalidInput)
		}
		if len(matchedKinds) == 1 {
			return writeTags(w, outputOpts, matchedPath, matchedTags)
		}
		return writeTags(w, outputOpts, remoteCatalog.RepositoryPath(catalog.Reference{Kind: kinds[0], Name: remoteRef.Name}), nil)
	}

	// List tags
	repoPath := remoteCatalog.RepositoryPath(ref)

	tags, err := remoteCatalog.ListTags(ctx, ref)
	if err != nil {
		w.Errorf("failed to list tags: %v", err)
		hintOnCatalogAuthError(ctx, w, remoteRef.Registry, catalog.CanonicalRemoteCatalogID(remoteRef.Registry, remoteRef.Repository), "", err)
		return exitcode.WithCode(err, exitcode.CatalogError)
	}

	return writeTags(w, outputOpts, repoPath, tags)
}

// writeTags renders the tag list, handling the empty case per output format:
// structured consumers get a parseable empty document, human formats get an
// stderr notice, and quiet stays silent.
func writeTags(w *writer.Writer, outputOpts *kvx.OutputOptions, repoPath string, tags []catalog.TagInfo) error {
	if len(tags) == 0 {
		if kvx.IsStructuredFormat(outputOpts.Format) || kvx.IsQuietFormat(outputOpts.Format) ||
			kvx.IsDiagramFormat(outputOpts.Format) || outputOpts.Format == kvx.OutputFormatTest ||
			outputOpts.Interactive || outputOpts.Expression != "" ||
			outputOpts.Where != "" || outputOpts.FormatExplicit {
			return outputOpts.Write([]TagsListItem{})
		}
		w.WarnStderrf("No tags found for %s", repoPath)
		return nil
	}

	items := make([]TagsListItem, len(tags))
	for i, t := range tags {
		items[i] = TagsListItem{
			Tag:      t.Tag,
			IsSemver: t.IsSemver,
			Version:  t.Version,
		}
	}

	return outputOpts.Write(items)
}
