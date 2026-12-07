// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/go-logr/logr"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/auth"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	appconfig "github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
)

//go:embed solution_schema.json
var solutionSchemaJSON []byte

// solutionColumnHints caps visible table columns so bordered kvx tables fit
// standard ~90-120 column terminals while expanding description on wider ones.
var solutionColumnHints = map[string]tui.ColumnHint{
	"name":        {DisplayName: "Name", MaxWidth: 48, Priority: 20, Required: true},
	"version":     {DisplayName: "Version", MaxWidth: 14, Priority: 15},
	"catalog":     {DisplayName: "Catalog", MaxWidth: 16, Priority: 12},
	"description": {DisplayName: "Description", MaxWidth: 28, Priority: 8, Flex: true},
	"displayName": {Hidden: true, DisplayName: "Display Name"},
	"category":    {Hidden: true},
	"kind":        {Hidden: true},
}

// catalogItem is a homogeneous row representation for 0-arg solution listing.
// Fields omit omitempty so every row has an identical key set for kvx card-list
// detection and CEL -e/-w filtering.
type catalogItem struct {
	Name        string `json:"name" yaml:"name"`
	Version     string `json:"version" yaml:"version"`
	DisplayName string `json:"displayName" yaml:"displayName"`
	Description string `json:"description" yaml:"description"`
	Category    string `json:"category" yaml:"category"`
	Kind        string `json:"kind" yaml:"kind"`
	Catalog     string `json:"catalog" yaml:"catalog"`
}

// ListSolutions lists solutions from the target catalog (-c/--catalog) or the
// ordered catalog chain (local, default, and official fallback).
func (o *CmdOptionsVersion) ListSolutions(ctx context.Context) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)
	if w == nil && o.IOStreams != nil {
		w = writer.New(o.IOStreams, o.CliParams)
		ctx = writer.WithWriter(ctx, w)
	}

	if err := flags.ValidateKvxOutputFormat(o.Output); err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	bin := o.binaryName()
	noColor := o.CliParams != nil && o.CliParams.NoColor
	outputOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(bin+" get solution"),
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputColumnOrder([]string{"name", "version", "catalog", "description", "displayName", "category", "kind"}),
		kvx.WithOutputDisplaySchemaJSON(solutionSchemaJSON),
		kvx.WithOutputColumnHints(solutionColumnHints),
	)

	var (
		artifacts []catalog.ArtifactInfo
		degraded  *catalog.AuthDegradedError
		err       error
	)
	if o.Catalog != "" {
		artifacts, degraded, err = o.listSingleCatalogSolutions(ctx, *lgr, w)
		if err != nil {
			return err
		}
	} else {
		artifacts, degraded = o.listChainCatalogSolutions(ctx, *lgr, w)
	}

	rawResultCount := len(artifacts)
	if !catalog.IncludePreReleaseFromContext(ctx) {
		filtered := make([]catalog.ArtifactInfo, 0, len(artifacts))
		for _, a := range artifacts {
			if !catalog.IsPreRelease(a.Reference.Version) {
				filtered = append(filtered, a)
			}
		}
		artifacts = filtered
	}

	structured := kvx.IsStructuredFormat(outputOpts.Format)
	quiet := kvx.IsQuietFormat(outputOpts.Format) || (o.CliParams != nil && o.CliParams.IsQuiet)

	items := deduplicateAndFormatSolutions(artifacts)
	if len(items) == 0 {
		if degraded != nil && rawResultCount == 0 {
			var writeErr error
			if structured {
				writeErr = outputOpts.Write([]catalogItem{})
			}
			renderDegradedSignal(ctx, w, bin, degraded, structured, quiet, true)
			authErr := fmt.Errorf("%w; run %s", degraded, authLoginHint(ctx, bin, degraded.Registry, degraded.Handler))
			if writeErr != nil {
				authErr = fmt.Errorf("%w (failed to write empty result: %w)", authErr, writeErr)
			}
			return exitcode.WithCode(authErr, exitcode.CatalogError)
		}
		if degraded != nil {
			renderDegradedSignal(ctx, w, bin, degraded, structured, quiet, false)
		}
		if flags.ShouldUseKvx(&o.KvxOutputFlags) || structured || kvx.IsQuietFormat(outputOpts.Format) {
			return outputOpts.Write([]catalogItem{})
		}
		if !quiet && w != nil {
			w.EmptyState("No solutions found in catalog.", fmt.Sprintf("Try '%s get solution .' to inspect a solution in the current directory.", bin))
		}
		return nil
	}

	if degraded != nil {
		renderDegradedSignal(ctx, w, bin, degraded, structured, quiet, false)
	}

	if !structured && !kvx.IsDiagramFormat(outputOpts.Format) && outputOpts.Format != kvx.OutputFormatTest && !o.Interactive && o.Expression == "" {
		if outputOpts.Where != "" {
			filtered, filterErr := kvx.FilterSliceWhere(outputOpts.Where, items, nil)
			if filterErr != nil {
				if w != nil {
					w.Errorf("%v", filterErr)
				}
				return exitcode.WithCode(filterErr, exitcode.InvalidInput)
			}
			items = filtered
			outputOpts.Where = ""
		}
		items = collapseDisplayDescriptions(items)
	}

	return outputOpts.Write(items)
}

// collapseDisplayDescriptions normalizes embedded newlines and surrounding
// whitespace in multiline descriptions to single spaces for non-interactive
// visual/table display so cells never emit literal '\n' escape sequences.
func collapseDisplayDescriptions(items []catalogItem) []catalogItem {
	out := make([]catalogItem, len(items))
	for i, it := range items {
		if strings.ContainsAny(it.Description, "\r\n") {
			it.Description = strings.Join(strings.Fields(it.Description), " ")
		}
		out[i] = it
	}
	return out
}

// listChainCatalogSolutions queries locally built solutions in the local catalog
// (excluding cached remote entries where Reference.Remote is set, which belong
// to the remote tiers) followed by catalog.DefaultListCatalogs in chain order.
func (o *CmdOptionsVersion) listChainCatalogSolutions(ctx context.Context, lgr logr.Logger, w *writer.Writer) ([]catalog.ArtifactInfo, *catalog.AuthDegradedError) {
	var (
		artifacts         []catalog.ArtifactInfo
		aggregateDegraded *catalog.AuthDegradedError
	)

	localCatalog, err := catalog.NewLocalCatalog(lgr)
	if err == nil {
		if localArtifacts, listErr := localCatalog.List(ctx, catalog.ArtifactKindSolution, ""); listErr == nil {
			for _, a := range localArtifacts {
				if a.Reference.Remote == "" {
					artifacts = append(artifacts, a)
				}
			}
		} else {
			lgr.V(1).Info("failed to list local solutions", "error", listErr)
		}
	} else {
		lgr.V(1).Info("local catalog not available", "error", err)
	}

	cfg := appconfig.FromContext(ctx)
	if cfg == nil {
		return artifacts, nil
	}

	remoteCatalogs := catalog.DefaultListCatalogs(cfg)
	if len(remoteCatalogs) == 0 {
		return artifacts, nil
	}

	credStore, _ := catalog.NewCredentialStoreFromContext(ctx, lgr)
	authReg := auth.RegistryFromContext(ctx)

	seenCatalogs := make(map[string]bool, len(remoteCatalogs))
	for _, catCfg := range remoteCatalogs {
		if catCfg.URL == "" || !catCfg.ServesArtifactKind(appconfig.CatalogArtifactKindSolution) {
			continue
		}
		dedupKey := catCfg.Name + "|" + catCfg.URL
		if seenCatalogs[dedupKey] {
			continue
		}
		seenCatalogs[dedupKey] = true

		rc, buildErr := catalog.BuildRemoteCatalogFromConfig(catCfg, credStore, authReg, lgr)
		if buildErr != nil {
			continue
		}

		listCtx := catalog.WithCredentialRejections(ctx)
		remoteArtifacts, listErr := rc.List(listCtx, catalog.ArtifactKindSolution, "")
		if degraded := catalog.CredentialRejection(listCtx); degraded != nil && aggregateDegraded == nil {
			aggregateDegraded = degraded
		}
		if listErr != nil {
			lgr.V(1).Info("failed to list remote solutions", "catalog", catCfg.Name, "error", listErr)
			if w != nil {
				w.Verbosef("Skipping remote catalog %q: %v", catCfg.Name, listErr)
			}
			continue
		}
		artifacts = append(artifacts, remoteArtifacts...)
	}

	return artifacts, aggregateDegraded
}

// listSingleCatalogSolutions queries a single catalog explicitly requested via
// -c/--catalog (local, configured catalog name, or OCI registry URL).
func (o *CmdOptionsVersion) listSingleCatalogSolutions(ctx context.Context, lgr logr.Logger, w *writer.Writer) ([]catalog.ArtifactInfo, *catalog.AuthDegradedError, error) {
	if strings.EqualFold(o.Catalog, appconfig.CatalogNameLocal) {
		localCatalog, err := catalog.NewLocalCatalog(lgr)
		if err != nil {
			if w != nil {
				w.Errorf("failed to open local catalog: %v", err)
			}
			return nil, nil, exitcode.WithCode(err, exitcode.CatalogError)
		}
		localArtifacts, err := localCatalog.List(ctx, catalog.ArtifactKindSolution, "")
		if err != nil {
			if w != nil {
				w.Errorf("failed to list local solutions: %v", err)
			}
			return nil, nil, exitcode.WithCode(err, exitcode.CatalogError)
		}
		artifacts := make([]catalog.ArtifactInfo, 0, len(localArtifacts))
		for _, a := range localArtifacts {
			if a.Reference.Remote == "" {
				artifacts = append(artifacts, a)
			}
		}
		return artifacts, nil, nil
	}

	cfg := appconfig.FromContext(ctx)
	if cfg != nil && o.Catalog == appconfig.CatalogNameOfficial && cfg.Settings.DisableOfficialCatalog {
		err := fmt.Errorf("official catalog is disabled (settings.disableOfficialCatalog); unset it to list the official catalog")
		if w != nil {
			w.Errorf("%v", err)
		}
		return nil, nil, exitcode.WithCode(err, exitcode.InvalidInput)
	}

	var catCfg appconfig.CatalogConfig
	if cfg != nil {
		if configured, ok := cfg.GetCatalog(o.Catalog); ok {
			if !configured.ServesArtifactKind(appconfig.CatalogArtifactKindSolution) {
				return nil, nil, nil
			}
			if configured.Type != appconfig.CatalogTypeOCI || configured.URL == "" {
				err := fmt.Errorf("catalog %q has no OCI URL configured", o.Catalog)
				if w != nil {
					w.Errorf("%v", err)
				}
				return nil, nil, exitcode.WithCode(err, exitcode.ConfigError)
			}
			catCfg = *configured
		}
	}

	if catCfg.URL == "" {
		if !catalog.LooksLikeCatalogURL(o.Catalog) {
			err := fmt.Errorf("catalog %q not found in configuration", o.Catalog)
			if w != nil {
				w.Errorf("%v", err)
			}
			return nil, nil, exitcode.WithCode(err, exitcode.ConfigError)
		}
		catCfg = appconfig.CatalogConfig{
			Name: catalog.ResolveCatalogDisplayName(ctx, o.Catalog),
			Type: appconfig.CatalogTypeOCI,
			URL:  o.Catalog,
		}
	}

	credStore, _ := catalog.NewCredentialStoreFromContext(ctx, lgr)
	rc, err := catalog.BuildRemoteCatalogFromConfig(catCfg, credStore, auth.RegistryFromContext(ctx), lgr)
	if err != nil {
		if w != nil {
			w.Errorf("failed to create remote catalog %q: %v", catCfg.Name, err)
		}
		return nil, nil, exitcode.WithCode(err, exitcode.CatalogError)
	}

	listCtx := catalog.WithCredentialRejections(ctx)
	artifacts, err := rc.List(listCtx, catalog.ArtifactKindSolution, "")
	degraded := catalog.CredentialRejection(listCtx)
	if err != nil {
		if catalog.IsEnumerationNotSupported(err) {
			if w != nil {
				w.WarnStderrf("Catalog %q does not support repository enumeration.", catCfg.Name)
			}
			return nil, degraded, nil
		}
		if w != nil {
			w.Errorf("failed to list solutions from catalog %q: %v", catCfg.Name, err)
		}
		return nil, degraded, exitcode.WithCode(err, exitcode.CatalogError)
	}
	return artifacts, degraded, nil
}

// authLoginHint returns the CLI command to refresh credentials for registry.
func authLoginHint(ctx context.Context, bin, registry, handler string) string {
	if handler == "" {
		var customHandlers []appconfig.CustomOAuth2Config
		if cfg := appconfig.FromContext(ctx); cfg != nil {
			customHandlers = cfg.Auth.CustomOAuth2
		}
		handler = catalog.InferAuthHandler(registry, customHandlers)
	}
	if handler != "" {
		return fmt.Sprintf("%s auth login %s", bin, handler)
	}
	return fmt.Sprintf("%s catalog login %s", bin, registry)
}

// renderDegradedSignal emits a stderr diagnostic (and machine-readable JSON
// marker under structured output) when stored credentials were rejected and
// listing fell back to anonymous access.
func renderDegradedSignal(ctx context.Context, w *writer.Writer, bin string, degraded *catalog.AuthDegradedError, structured, quiet, fatal bool) {
	if quiet || w == nil {
		return
	}
	sourceDesc := "your stored credentials"
	switch {
	case degraded.CredentialSource != "":
		sourceDesc = "your " + degraded.CredentialSource
	case degraded.Handler != "":
		sourceDesc = fmt.Sprintf("your %s auth handler credentials", degraded.Handler)
	}

	if fatal {
		w.Errorf("Cannot list catalog %s: rejected %s, and anonymous access found nothing.", degraded.Registry, sourceDesc)
	} else {
		w.WarnStderrf("Catalog listing is incomplete: rejected %s for %s -- showing anonymous results only.", sourceDesc, degraded.Registry)
	}
	w.PlainStderrf("  To fix: %s", authLoginHint(ctx, bin, degraded.Registry, degraded.Handler))

	if structured {
		marker := map[string]any{
			"degraded": true,
			"authError": map[string]any{
				"registry":         degraded.Registry,
				"handler":          degraded.Handler,
				"credentialSource": degraded.CredentialSource,
			},
		}
		if data, err := json.Marshal(marker); err == nil {
			w.PlainStderrf("%s", string(data))
		}
	}
}

// deduplicateAndFormatSolutions deduplicates artifacts by name in chain order
// (keeping the highest version within the same catalog, while earlier catalogs
// in the chain take precedence over later fallbacks unless unversioned) and
// returns alphabetically sorted display items.
func deduplicateAndFormatSolutions(artifacts []catalog.ArtifactInfo) []catalogItem {
	if len(artifacts) == 0 {
		return []catalogItem{}
	}

	selectedByName := make(map[string]catalog.ArtifactInfo, len(artifacts))
	for _, a := range artifacts {
		existing, ok := selectedByName[a.Reference.Name]
		if !ok {
			selectedByName[a.Reference.Name] = a
			continue
		}
		if existing.Reference.Version == nil && a.Reference.Version != nil {
			selectedByName[a.Reference.Name] = a
			continue
		}
		if existing.Catalog == a.Catalog && a.Reference.Version != nil &&
			(existing.Reference.Version == nil || a.Reference.Version.GreaterThan(existing.Reference.Version)) {
			selectedByName[a.Reference.Name] = a
		}
	}

	items := make([]catalogItem, 0, len(selectedByName))
	for _, a := range selectedByName {
		version := ""
		if a.Reference.Version != nil {
			version = a.Reference.Version.String()
		}
		displayName := a.Annotations[catalog.AnnotationDisplayName]
		if displayName == "" {
			displayName = a.Annotations[catalog.AnnotationTitle]
		}
		items = append(items, catalogItem{
			Name:        a.Reference.Name,
			Version:     version,
			DisplayName: displayName,
			Description: a.Annotations[catalog.AnnotationDescription],
			Category:    a.Annotations[catalog.AnnotationCategory],
			Kind:        string(a.Reference.Kind),
			Catalog:     a.Catalog,
		})
	}

	sort.Slice(items, func(i, j int) bool { return items[i].Name < items[j].Name })
	return items
}
