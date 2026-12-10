// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package provider

import (
	"context"
	"fmt"
	"maps"
	"path/filepath"
	"strings"

	_ "embed"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/config"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/paths"
	"github.com/oakwood-commons/scafctl/pkg/plugin"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/provider/builtin"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/provider/official"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed provider_schema.json
var providerSchemaJSON []byte

//go:embed provider_detail_schema.json
var providerDetailSchemaJSON []byte

//go:embed operation_detail_schema.json
var operationDetailSchemaJSON []byte

// Options holds configuration for the get provider command
type Options struct {
	BinaryName string
	IOStreams  *terminal.IOStreams
	CliParams  *settings.Run

	// kvx output integration
	flags.KvxOutputFlags

	// Filter options
	Capability string // Filter by capability
	Category   string // Filter by category
	Operation  string // Show details for a single operation of a named provider

	// For dependency injection in tests
	registry              *provider.Registry
	resolvePluginProvider func(ctx context.Context, name string) (provider.Provider, func(), error)
}

// CommandProvider creates the 'get provider' subcommand
func CommandProvider(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	options := &Options{}
	binName := cliParams.BinaryName
	if binName == "" {
		binName = settings.CliBinaryName
	}

	cCmd := &cobra.Command{
		Use:     "provider [name]",
		Aliases: []string{"providers", "prov", "p"},
		Short:   "List or get provider information",
		Long: strings.ReplaceAll(`List all registered providers or get details about a specific provider.

Without arguments, prints a simple list of provider names and descriptions.
Use -i/--interactive to launch a rich kvx TUI for browsing, filtering, and
viewing provider details using a card-list and sectioned detail view.

With a provider name argument, shows detailed information about that provider
including its operations, full schema, examples, and configuration options.
Use -o card for a width-wrapped kvx detail card, or -i/--interactive to launch
the x-kvx-form input builder with WhatIf preview and execution. Use
--operation <op> with a provider name to inspect or interactively run a single
operation.

OUTPUT FORMATS:
  (default) Simple list of provider names and descriptions
  table     Table view with key information
  card      Width-wrapped static detail card
  json      Full provider information as JSON
  yaml      Full provider information as YAML
  quiet     Provider names only (one per line)

FILTERS:
  --capability  Filter providers by supported capability (from, transform, validation, action)
  --category    Filter providers by category (network, storage, security, etc.)
  --operation   Show details for a single operation (requires a provider name)

Examples:
  # List all providers
  scafctl get providers

  # Browse providers interactively
  scafctl get providers -i

  # List providers in table format
  scafctl get providers -o table

  # List providers supporting transform capability
  scafctl get providers --capability=transform

  # Get details about a specific provider
  scafctl get provider http

  # Inspect a single operation on an operation-based provider
  scafctl get provider github --operation create_issue

  # Open the interactive input builder for a provider
  scafctl get provider http -i

  # Render provider details as a static kvx card
  scafctl get provider http -o card

  # Get provider details as JSON
  scafctl get provider http -o json`, settings.CliBinaryName, binName),
		RunE: func(cCmd *cobra.Command, args []string) error {
			ctx := settings.IntoContext(cCmd.Context(), cliParams)

			options.IOStreams = ioStreams
			options.CliParams = cliParams
			options.BinaryName = cliParams.BinaryName

			if len(args) > 0 {
				return options.RunGetProvider(ctx, args[0])
			}
			if options.Operation != "" {
				err := fmt.Errorf("--operation requires a provider name argument (e.g., '%s get provider <name> --operation %s')", binName, options.Operation)
				if w := writer.FromContext(ctx); w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.ValidationFailed)
			}
			return options.RunListProviders(ctx)
		},
		SilenceUsage: true,
	}

	// Add kvx output flags (-o, -i, -e, -w)
	flags.AddKvxOutputFlagsToStruct(cCmd, &options.KvxOutputFlags)

	// Filter flags
	cCmd.Flags().StringVar(&options.Capability, "capability", "", "Filter by capability (from, transform, validation, action)")
	cCmd.Flags().StringVar(&options.Category, "category", "", "Filter by category")
	cCmd.Flags().StringVar(&options.Operation, "operation", "", "Show details for a single operation (requires a provider name)")

	return cCmd
}

// Summary is the table-friendly output for provider listing.
type Summary struct {
	Name         string `json:"name" yaml:"name" required:"true"`
	DisplayName  string `json:"displayName" yaml:"displayName"`
	Version      string `json:"version" yaml:"version"`
	Source       string `json:"source" yaml:"source"`
	Category     string `json:"category" yaml:"category"`
	Capabilities string `json:"capabilities" yaml:"capabilities"`
	Description  string `json:"description" yaml:"description"`
	Deprecated   bool   `json:"deprecated" yaml:"deprecated"`
	Beta         bool   `json:"beta" yaml:"beta"`
}

// RunListProviders lists all providers
func (o *Options) RunListProviders(ctx context.Context) error {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	if o.BinaryName == "" {
		o.BinaryName = settings.CliBinaryName
	}

	reg := o.getRegistry(ctx)
	providers := reg.ListProviders()
	lgr.V(1).Info("loaded built-in provider registry", "count", len(providers))
	if w != nil {
		w.Verbosef("Found %d built-in providers", len(providers))
	}

	// Build structured output across built-in, official, and cached plugin providers,
	// then apply capability/category filters across the unified set.
	output := make([]Summary, 0, len(providers))
	for _, p := range providers {
		desc := p.Descriptor()
		lgr.V(3).Info("including built-in provider", "name", desc.Name)
		output = append(output, Summary{
			Name:         desc.Name,
			DisplayName:  desc.DisplayName,
			Version:      desc.Version.String(),
			Source:       "builtin",
			Description:  desc.Description,
			Capabilities: strings.Join(CapabilitiesToStrings(desc.Capabilities), ", "),
			Category:     desc.Category,
			Deprecated:   desc.IsDeprecated,
			Beta:         desc.Beta,
		})
	}

	output = o.appendOfficialProviders(ctx, output)
	output = o.appendCachedPlugins(ctx, output)

	beforeCount := len(output)
	output = o.filterSummaries(output)
	lgr.V(2).Info("applied filters to providers",
		"capability", o.Capability,
		"category", o.Category,
		"before", beforeCount,
		"after", len(output),
	)
	if w != nil && (o.Capability != "" || o.Category != "") {
		w.Verbosef("After filtering (capability=%q, category=%q): %d providers", o.Capability, o.Category, len(output))
	}

	if w != nil {
		w.Verbosef("Total providers: %d", len(output))
	}
	lgr.V(1).Info("total providers to display", "count", len(output))

	return o.writeOutput(ctx, output)
}

// RunGetProvider gets details about a specific provider
func (o *Options) RunGetProvider(ctx context.Context, name string) error {
	if o.BinaryName == "" {
		o.BinaryName = settings.CliBinaryName
	}

	lgr := logger.FromContext(ctx)
	lgr.V(1).Info("looking up provider", "name", name)

	reg := o.getRegistry(ctx)
	p, ok := reg.Get(name)
	if !ok {
		lgr.V(1).Info("provider not found in built-in registry, checking official registry", "name", name)
		// Check if it's an official provider
		if officialReg := official.RegistryFromContext(ctx); officialReg != nil {
			if op, found := officialReg.Get(name); found {
				lgr.V(1).Info("found provider in official registry", "name", name)

				// Attempt to load full schema from cached binary under active signature policy.
				var cachedProbeErr error
				res, cached, resolveErr := plugin.ResolveCachedPlugin(ctx, op.ToPluginDependency(), plugin.CachedResolveConfig{
					BinaryName: o.BinaryName,
					Logger:     *lgr,
				})
				if res.Release != nil {
					defer res.Release()
				}
				if resolveErr != nil {
					cachedProbeErr = resolveErr
					lgr.V(1).Info("cached official plugin blocked by policy, falling back to minimal metadata", "name", name, "error", resolveErr)
				} else if cached {
					lgr.V(1).Info("probing cached official plugin for full schema", "name", name, "path", res.Path)
					fp, hasFP := plugin.StatBinaryFingerprint(res.Path)
					desc, probeErr := plugin.ProbePluginDescriptor(ctx, res.Path, name)
					if probeErr == nil && desc != nil {
						if hasFP {
							_ = o.descriptorCache().PutForFingerprint(name, fp, *desc)
						}
						return o.renderResolvedDescriptor(ctx, desc, "official", map[string]any{
							"version": res.Version,
						})
					}
					cachedProbeErr = probeErr
					lgr.V(1).Info("failed to probe official plugin descriptor, falling back to minimal metadata", "name", name, "error", probeErr)
				}

				if o.Operation != "" {
					var err error
					if cachedProbeErr != nil {
						err = fmt.Errorf("cannot inspect operation %q for official provider %q: failed to load cached plugin descriptor: %w",
							o.Operation, name, cachedProbeErr)
					} else {
						err = fmt.Errorf("cannot inspect operation %q for official provider %q: plugin is not cached locally (run '%s plugins install %s --kind provider' first)",
							o.Operation, name, o.BinaryName, op.Name)
					}
					if w := writer.FromContext(ctx); w != nil {
						w.Errorf("%s", provdetail.SanitizeInlineText(err.Error()))
					}
					return exitcode.WithCode(err, exitcode.FileNotFound)
				}

				// Fallback: minimal metadata with hint.
				if !o.useDefaultDetailView() {
					detail := official.Detail(op)
					detail["hint"] = fmt.Sprintf("Run '%s plugins install %s --kind provider' to fetch the plugin and view full schema", o.BinaryName, op.Name)
					return o.writeDetailOutput(ctx, detail)
				}

				// Default: human-readable text
				w := writer.FromContext(ctx)
				if w != nil {
					w.Plainlnf("Provider %q is an official plugin provider (catalog: %s, version: %s).\n"+
						"It is auto-fetched on first use in a solution. Use '%s plugins install %s --kind provider' to pre-fetch and view full schema.",
						name, official.CatalogName, op.DefaultVersion, o.BinaryName, op.Name)
				}
				return nil
			}
			lgr.V(1).Info("provider not found in official registry either", "name", name)
		} else {
			lgr.V(1).Info("official registry not available in context")
		}

		// Fallback: check the local plugin cache while honoring signature and official-catalog policy.
		resolveCtx, excludeOfficial := providerResolveContext(ctx)
		res, found, resolveErr := plugin.ResolveCachedPlugin(
			resolveCtx,
			solution.PluginDependency{Name: name, Kind: solution.PluginKindProvider},
			plugin.CachedResolveConfig{
				BinaryName: o.BinaryName,
				Logger:     *lgr,
			},
		)
		if res.Release != nil {
			defer res.Release()
		}
		if resolveErr == nil && found && !isExcludedOfficialCacheHit(ctx, excludeOfficial, res) {
			binPath, version := res.Path, res.Version
			// Probe the cached binary for its full descriptor.
			lgr.V(1).Info("probing cached plugin for full schema", "name", name, "path", binPath)
			fp, hasFP := plugin.StatBinaryFingerprint(binPath)
			if desc, probeErr := plugin.ProbePluginDescriptor(ctx, binPath, name); probeErr == nil && desc != nil {
				if hasFP {
					_ = o.descriptorCache().PutForFingerprint(name, fp, *desc)
				}
				lgr.V(1).Info("found provider in plugin cache with full descriptor", "name", name, "version", version)
				return o.renderResolvedDescriptor(ctx, desc, "local", map[string]any{
					"version": version,
					"path":    binPath,
				})
			}
			lgr.V(1).Info("cached binary failed full probe", "name", name, "path", binPath)

			// Validate the cached binary at least exposes providers before reporting it.
			if _, ok := plugin.ProbePluginDescription(ctx, binPath, name); !ok {
				lgr.V(1).Info("cached binary is not a valid provider plugin", "name", name, "path", binPath)
			} else {
				if o.Operation != "" {
					err := fmt.Errorf("cannot inspect operation %q for cached plugin provider %q: full descriptor is unavailable", o.Operation, name)
					if w := writer.FromContext(ctx); w != nil {
						w.Errorf("%s", provdetail.SanitizeInlineText(err.Error()))
					}
					return exitcode.WithCode(err, exitcode.FileNotFound)
				}
				lgr.V(1).Info("found provider in plugin cache (minimal info)", "name", name, "version", version, "path", binPath)
				w := writer.FromContext(ctx)
				cachedDetail := map[string]any{
					"name":    name,
					"version": version,
					"source":  "local",
					"path":    binPath,
				}
				if !o.useDefaultDetailView() {
					return o.writeDetailOutput(ctx, cachedDetail)
				}
				if w != nil {
					w.Plainlnf("Provider %q is a locally cached plugin provider (version: %s).\n"+
						"Binary: %s\n"+
						"Use '%s run provider %s' to execute it directly.", name, version, binPath, o.BinaryName, name)
				}
				return nil
			}
		}

		err := fmt.Errorf("provider %q not found", name)
		if w := writer.FromContext(ctx); w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.FileNotFound)
	}

	lgr.V(1).Info("found provider in built-in registry", "name", name)
	return o.renderResolvedDescriptor(ctx, p.Descriptor(), "builtin", nil)
}

// useDefaultDetailView reports whether the default kvx detail card view
// should be rendered rather than raw structured/expression output.
func (o *Options) useDefaultDetailView() bool {
	return (o.Output == "auto" || o.Output == "") && !o.Interactive && o.Expression == "" && o.Where == ""
}

// shouldFormatDetailCard reports whether provider/operation detail output
// will be rendered as an x-kvx-detail card (default non-interactive auto or
// explicit -o card without CEL filtering, including -i -o card) and therefore
// needs card-tuned sanitization, schema normalization, and display-schema
// attachment. Explicit non-card interactive formats (-i -o tree, -i -o table)
// bypass card projection so nested operation schemas remain intact.
func (o *Options) shouldFormatDetailCard() bool {
	if o.Expression != "" || o.Where != "" {
		return false
	}
	parsedFmt, _ := kvx.ParseOutputFormat(o.Output)
	return o.useDefaultDetailView() || parsedFmt == kvx.OutputFormatCard
}

// prepareProviderDetailRender constructs the detail payload and optional
// x-kvx-detail display schema for a provider or single operation.
func (o *Options) prepareProviderDetailRender(desc *provider.Descriptor, op *provider.OperationDescriptor, source string, extra map[string]any) (map[string]any, []byte) {
	if op != nil {
		output := provdetail.BuildOperationDetail(*op)
		output["provider"] = desc.Name
		output["source"] = source
		if o.shouldFormatDetailCard() {
			return formatDetailCardData(output, false, desc.IsWriteOperation), operationDetailSchemaJSON
		}
		return output, nil
	}

	output := BuildProviderDetail(*desc)
	if source != "" {
		output["source"] = source
	}
	for k, v := range extra {
		output[k] = v
	}
	if o.shouldFormatDetailCard() {
		return formatDetailCardData(output, true, desc.IsWriteOperation), providerDetailSchemaJSON
	}
	return output, nil
}

// renderResolvedDescriptor renders either a single operation (--operation) or
// the full provider descriptor through kvx (x-kvx-detail card on -o auto/-o card,
// x-kvx-form on plain -i, and unprojected structured data for -o json|yaml|csv|toml|quiet,
// -i -o tree|table, and CEL filters).
func (o *Options) renderResolvedDescriptor(ctx context.Context, desc *provider.Descriptor, source string, extra map[string]any) error {
	if o.Operation != "" {
		if len(desc.Operations) == 0 {
			err := fmt.Errorf("provider %q does not declare per-operation metadata", desc.Name)
			if w := writer.FromContext(ctx); w != nil {
				w.Errorf("%s", provdetail.SanitizeInlineText(err.Error()))
			}
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
		op := desc.GetOperation(o.Operation)
		if op == nil {
			err := fmt.Errorf("operation %q not found on provider %q (available: %s)",
				o.Operation, desc.Name, provdetail.FormatAvailableOperations(desc.OperationNames()))
			if w := writer.FromContext(ctx); w != nil {
				w.Errorf("%s", provdetail.SanitizeInlineText(err.Error()))
			}
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}
		if flags.ShouldLaunchInteractiveForm(&o.KvxOutputFlags) {
			return o.launchInteractiveProviderForm(ctx, desc)
		}
		output, detailSchema := o.prepareProviderDetailRender(desc, op, source, nil)
		return o.writeDetailOutputWithSchema(ctx, output, detailSchema)
	}

	if flags.ShouldLaunchInteractiveForm(&o.KvxOutputFlags) {
		return o.launchInteractiveProviderForm(ctx, desc)
	}

	output, detailSchema := o.prepareProviderDetailRender(desc, nil, source, extra)
	return o.writeDetailOutputWithSchema(ctx, output, detailSchema)
}

// formatDetailCardData returns a display copy of a provider/operation detail
// map tuned for x-kvx-detail card rendering:
//   - sanitizes plugin-supplied text fields against terminal escape injection
//   - formats YAML examples as readable code blocks
//   - projects operations rows to compact summary columns (omitting nested schemas)
//   - converts boolean status flags into human-readable labels for inline headers
//   - normalizes scalar, scalar-array, and patternProperties operation schemas
//     so layout: "schema" renders their constraints cleanly
//
// Structured formats (-o json/yaml/etc.) and CEL expressions receive the raw
// map untouched.
func formatDetailCardData(raw map[string]any, isProvider bool, isWriteOp func(string) bool) map[string]any {
	view := maps.Clone(raw)
	for _, key := range []string{"name", "displayName", "provider", "source", "category", "version", "apiVersion", "deprecationMessage"} {
		if s, ok := view[key].(string); ok && s != "" {
			view[key] = provdetail.SanitizeInlineText(s)
		}
	}
	if desc, ok := view["description"].(string); ok && desc != "" {
		view["description"] = provdetail.SanitizeMultilineText(desc)
	}
	for _, listKey := range []string{"capabilities", "tags"} {
		if items, ok := view[listKey].([]string); ok && len(items) > 0 {
			clean := make([]string, len(items))
			for i, item := range items {
				clean[i] = provdetail.SanitizeInlineText(item)
			}
			view[listKey] = clean
		}
	}
	if name, _ := view["name"].(string); name != "" {
		if dn, _ := view["displayName"].(string); dn == name {
			delete(view, "displayName")
		}
	}

	if isProvider {
		if b, _ := view["beta"].(bool); b {
			view["beta"] = "BETA"
		} else {
			delete(view, "beta")
		}
		if d, _ := view["deprecated"].(bool); d {
			view["deprecated"] = "DEPRECATED"
		} else {
			delete(view, "deprecated")
		}
		if ops, ok := view["operations"].([]map[string]any); ok && len(ops) > 0 {
			delete(view, "writeOperations")
			rows := make([]map[string]any, 0, len(ops))
			for _, op := range ops {
				rawName := fmt.Sprint(op["name"])
				row := map[string]any{
					"name": provdetail.SanitizeInlineText(rawName),
				}
				if caps, ok := op["capabilities"].([]string); ok && len(caps) > 0 {
					cleanCaps := make([]string, len(caps))
					for i, c := range caps {
						cleanCaps[i] = provdetail.SanitizeInlineText(c)
					}
					row["capabilities"] = strings.Join(cleanCaps, ", ")
				}
				w, _ := op["isWrite"].(bool)
				if !w && isWriteOp != nil {
					w = isWriteOp(rawName)
				}
				if w {
					row["isWrite"] = "write"
				} else {
					row["isWrite"] = "read"
				}
				if dep, _ := op["deprecated"].(bool); dep {
					row["deprecated"] = "deprecated"
				}
				if desc, ok := op["description"].(string); ok && desc != "" {
					row["description"] = provdetail.SanitizeInlineText(desc)
				}
				rows = append(rows, row)
			}
			view["operations"] = rows
		}
	} else {
		rawName, _ := raw["name"].(string)
		w, _ := view["isWrite"].(bool)
		if !w && isWriteOp != nil {
			w = isWriteOp(rawName)
		}
		if w {
			view["isWrite"] = "write"
		} else {
			view["isWrite"] = "read-only"
		}
		if d, _ := view["deprecated"].(bool); d {
			view["deprecated"] = "DEPRECATED"
			if msg, _ := view["deprecationMessage"].(string); msg == "" {
				delete(view, "deprecationMessage")
			}
		} else {
			delete(view, "deprecated")
			delete(view, "deprecationMessage")
		}
		for _, schemaKey := range []string{"inputSchema", "outputSchema"} {
			if sm, ok := view[schemaKey].(map[string]any); ok {
				view[schemaKey] = normalizeOperationSchemaForCard(sm)
			}
		}
	}

	if examples, ok := view["examples"].([]map[string]any); ok && len(examples) > 0 {
		blocks := make([]string, 0, len(examples))
		for _, ex := range examples {
			var lines []string
			exName := provdetail.SanitizeInlineText(fmt.Sprint(ex["name"]))
			exDesc := ""
			if d, ok := ex["description"].(string); ok {
				exDesc = provdetail.SanitizeInlineText(d)
			}
			switch {
			case exName != "" && exDesc != "":
				lines = append(lines, fmt.Sprintf("# %s -- %s", exName, exDesc))
			case exName != "":
				lines = append(lines, "# "+exName)
			case exDesc != "":
				lines = append(lines, "# "+exDesc)
			}
			if y, ok := ex["yaml"].(string); ok {
				if cleanYAML := provdetail.SanitizeMultilineText(y); cleanYAML != "" {
					lines = append(lines, cleanYAML)
				}
			}
			if len(lines) > 0 {
				blocks = append(blocks, strings.Join(lines, "\n"))
			}
		}
		if len(blocks) > 0 {
			view["examples"] = strings.Join(blocks, "\n\n")
		}
	}
	return view
}

// normalizeOperationSchemaForCard recursively clones and adapts JSON Schemas
// for kvx's layout: "schema" renderer:
//   - sanitizes plugin-supplied title/description strings
//   - folds patternProperties into properties so pattern-keyed maps render
//   - wraps bare scalar root schemas and root arrays with scalar items so their
//     type, description, default, and enum constraints are displayed
func normalizeOperationSchemaForCard(sm map[string]any) map[string]any {
	return normalizeOperationSchemaNode(sm, true)
}

func normalizeOperationSchemaNode(sm map[string]any, isRoot bool) map[string]any {
	if sm == nil {
		return nil
	}
	norm := maps.Clone(sm)
	for _, tk := range []string{"title", "description"} {
		if s, ok := norm[tk].(string); ok && s != "" {
			norm[tk] = provdetail.SanitizeInlineText(s)
		}
	}

	var mergedProps map[string]any
	if props, ok := norm["properties"].(map[string]any); ok {
		mergedProps = make(map[string]any, len(props))
		for k, v := range props {
			cleanKey := provdetail.SanitizeInlineText(k)
			if child, isMap := v.(map[string]any); isMap {
				mergedProps[cleanKey] = normalizeOperationSchemaNode(child, false)
			} else {
				mergedProps[cleanKey] = v
			}
		}
	}
	if patProps, ok := norm["patternProperties"].(map[string]any); ok && len(patProps) > 0 {
		if mergedProps == nil {
			mergedProps = make(map[string]any, len(patProps))
		}
		for k, v := range patProps {
			cleanKey := provdetail.SanitizeInlineText(k)
			if _, exists := mergedProps[cleanKey]; exists {
				continue
			}
			if child, isMap := v.(map[string]any); isMap {
				mergedProps[cleanKey] = normalizeOperationSchemaNode(child, false)
			} else {
				mergedProps[cleanKey] = v
			}
		}
		delete(norm, "patternProperties")
	}
	if mergedProps != nil {
		norm["properties"] = mergedProps
		return norm
	}

	if addProps, ok := norm["additionalProperties"].(map[string]any); ok {
		norm["additionalProperties"] = normalizeOperationSchemaNode(addProps, false)
		return norm
	}
	if b, isBool := norm["additionalProperties"].(bool); isBool && b {
		return norm
	}

	if items, ok := norm["items"].(map[string]any); ok {
		normItems := normalizeOperationSchemaNode(items, false)
		norm["items"] = normItems
		if isRoot {
			// Root arrays with object items (items.properties) are natively expanded
			// by kvx; wrap scalar/unstructured items so type/enum/description render.
			if _, hasItemProps := normItems["properties"]; !hasItemProps {
				return map[string]any{
					"type": "object",
					"properties": map[string]any{
						"(items)": normItems,
					},
				}
			}
		}
		return norm
	}

	if isRoot {
		typ, _ := norm["type"].(string)
		if typ != "" && typ != "object" {
			return map[string]any{
				"type": "object",
				"properties": map[string]any{
					"(value)": norm,
				},
			}
		}
	}
	return norm
}

// BuildProviderDetail delegates to pkg/provider/detail.BuildProviderDetail.
func BuildProviderDetail(desc provider.Descriptor) map[string]any {
	return provdetail.BuildProviderDetail(desc)
}

// GenerateCLIExamples delegates to pkg/provider/detail.GenerateCLIExamples.
func GenerateCLIExamples(desc *provider.Descriptor) []string {
	return provdetail.GenerateCLIExamples(desc)
}

// SchemaPlaceholder delegates to pkg/provider/detail.SchemaPlaceholder.
func SchemaPlaceholder(name string, prop *jsonschema.Schema) string {
	return provdetail.SchemaPlaceholder(name, prop)
}

// BuildSchemaOutput delegates to pkg/provider/detail.BuildSchemaOutput.
func BuildSchemaOutput(schema *jsonschema.Schema) map[string]any {
	return provdetail.BuildSchemaOutput(schema)
}

// CapabilitiesToStrings delegates to pkg/provider/detail.CapabilitiesToStrings.
func CapabilitiesToStrings(caps []provider.Capability) []string {
	return provdetail.CapabilitiesToStrings(caps)
}

// getRegistry returns the provider registry
func (o *Options) getRegistry(ctx context.Context) *provider.Registry {
	lgr := logger.FromContext(ctx)

	if o.registry != nil {
		lgr.V(2).Info("using injected test registry")
		return o.registry
	}

	reg, err := builtin.DefaultRegistry(ctx)
	if err != nil {
		lgr.V(1).Info("failed to load default registry, falling back to global", "error", err)
		return provider.GetGlobalRegistry()
	}
	lgr.V(2).Info("using default built-in registry")
	return reg
}

// appendOfficialProviders appends official plugin providers from context to the output slice.
func (o *Options) appendOfficialProviders(ctx context.Context, output []Summary) []Summary {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	items := official.ListItems(ctx)
	if items == nil {
		lgr.V(1).Info("official provider registry not available in context")
		if w != nil {
			w.Verbosef("Official provider registry not available (check config: settings.disableOfficialProviders)")
		}
		return output
	}

	seen := make(map[string]bool, len(output))
	for _, s := range output {
		seen[s.Name] = true
	}

	var nilFetcher *plugin.Fetcher
	descCacheAllowed := nilFetcher.DescriptorCacheAllowed(ctx)
	descCache := o.descriptorCache()
	cache := plugin.NewCache(settings.PluginCacheDirFor(o.BinaryName))
	officialReg := official.RegistryFromContext(ctx)

	lgr.V(1).Info("loaded official provider registry", "count", len(items))
	if w != nil {
		w.Verbosef("Found %d official plugin providers (auto-fetched on first use)", len(items))
	}
	for _, item := range items {
		if seen[item.Name] {
			continue
		}
		lgr.V(3).Info("including official provider", "name", item.Name)
		summary := Summary{
			Name:         item.Name,
			DisplayName:  item.DisplayName,
			Version:      item.Version,
			Source:       item.Source,
			Capabilities: strings.Join(item.Capabilities, ", "),
			Description:  item.Description,
		}
		if descCacheAllowed && officialReg != nil {
			if offProv, hasOffProv := officialReg.Get(item.Name); hasOffProv {
				res, ok, err := plugin.ResolveCachedPlugin(ctx, offProv.ToPluginDependency(), plugin.CachedResolveConfig{
					Cache:      cache,
					BinaryName: o.BinaryName,
					Logger:     *lgr,
				})
				if res.Release != nil {
					res.Release()
				}
				if err == nil && ok {
					normVer := strings.TrimPrefix(res.Version, "v")
					if cached, warmOK := descCache.GetForBinary(item.Name, res.Path); warmOK && cached != nil && (normVer == "" || cached.Version == nil || cached.Version.String() == normVer) {
						enrichSummaryFromDescriptor(&summary, cached)
					} else if o.Category != "" || o.Capability != "" {
						fp, hasFP := plugin.StatBinaryFingerprint(res.Path)
						if probed, probeErr := plugin.ProbePluginDescriptor(ctx, res.Path, item.Name); probeErr == nil && probed != nil {
							if hasFP {
								_ = descCache.PutForFingerprint(item.Name, fp, *probed)
							}
							enrichSummaryFromDescriptor(&summary, probed)
						}
					}
				}
			}
		}
		output = append(output, summary)
	}
	return output
}

// appendCachedPlugins discovers locally cached plugin providers and adds them
// to the output list, skipping any names already present (builtin or official).
func (o *Options) appendCachedPlugins(ctx context.Context, output []Summary) []Summary {
	lgr := logger.FromContext(ctx)
	w := writer.FromContext(ctx)

	cacheDir := settings.PluginCacheDirFor(o.BinaryName)
	cache := plugin.NewCache(cacheDir)
	cached, err := cache.ListCurrentPlatform()
	if err != nil {
		lgr.V(1).Info("failed to list cached plugins", "error", err)
		return output
	}
	if len(cached) == 0 {
		return output
	}

	resolveCtx, excludeOfficial := providerResolveContext(ctx)

	// Build a set of already-listed names (plus official names) to avoid duplicates.
	seen := make(map[string]bool, len(output))
	for _, s := range output {
		seen[s.Name] = true
	}
	if officialReg := official.RegistryFromContext(ctx); officialReg != nil {
		for _, name := range officialReg.Names() {
			seen[name] = true
		}
	}

	var nilFetcher *plugin.Fetcher
	var descCache *plugin.DescriptorCache
	if nilFetcher.DescriptorCacheAllowed(ctx) {
		descCache = o.descriptorCache()
	}

	discovered := plugin.DiscoverCachedProviders(resolveCtx, plugin.CachedProviderProbeConfig{
		Cache:                  cache,
		CacheDir:               cacheDir,
		DescriptorCache:        descCache,
		BinaryName:             o.BinaryName,
		ExcludeOfficialCatalog: excludeOfficial,
		Logger:                 *lgr,
	}, seen)

	appended := 0
	for _, dp := range discovered {
		if seen[dp.Name] {
			continue
		}
		seen[dp.Name] = true
		desc := dp.Descriptor
		output = append(output, Summary{
			Name:         dp.Name,
			DisplayName:  desc.DisplayName,
			Version:      dp.Version,
			Source:       "local",
			Category:     desc.Category,
			Capabilities: strings.Join(CapabilitiesToStrings(desc.Capabilities), ", "),
			Description:  desc.Description,
			Deprecated:   desc.IsDeprecated,
			Beta:         desc.Beta,
		})
		appended++
	}

	// Fallback when a single-provider plugin binary exposes a provider name
	// different from its filename: resolve under policy, then probe description.
	for _, cp := range cached {
		if strings.HasPrefix(cp.Name, "auth-handler-") || seen[cp.Name] || provider.IsBuiltinProvider(cp.Name) {
			continue
		}
		res, ok, resolveErr := plugin.ResolveCachedPlugin(
			resolveCtx,
			solution.PluginDependency{Name: cp.Name, Kind: solution.PluginKindProvider},
			plugin.CachedResolveConfig{
				Cache:      cache,
				CacheDir:   cacheDir,
				BinaryName: o.BinaryName,
				Logger:     *lgr,
			},
		)
		if res.Release != nil {
			res.Release()
		}
		if resolveErr != nil || !ok || isExcludedOfficialCacheHit(ctx, excludeOfficial, res) {
			continue
		}
		description, ok := plugin.ProbePluginDescription(ctx, res.Path, cp.Name)
		if !ok {
			lgr.V(1).Info("skipping cached plugin (probe failed)", "name", cp.Name)
			continue
		}
		seen[cp.Name] = true
		output = append(output, Summary{
			Name:        cp.Name,
			DisplayName: cp.Name,
			Version:     res.Version,
			Source:      "local",
			Description: description,
		})
		appended++
	}

	lgr.V(1).Info("appended cached plugin providers", "count", appended)
	if w != nil && appended > 0 {
		w.Verbosef("Found %d locally cached plugin providers", appended)
	}

	return output
}

// denyAllCatalogSentinel keeps a catalogindex allowlist gate closed when
// excluding the official catalog leaves no permitted catalogs (passing an empty
// slice to WithAllowed opens the gate instead of denying all).
const denyAllCatalogSentinel = "\x00deny-all"

func providerResolveContext(ctx context.Context) (context.Context, bool) {
	cfg := config.FromContext(ctx)
	if cfg == nil || !cfg.Settings.DisableOfficialProviders {
		return ctx, false
	}

	ctxIdx := catalogindex.FromContext(ctx)
	if ctxIdx.HasAllowlist() || ctxIdx.HasPluginPolicies() {
		var allowed []string
		for _, entry := range ctxIdx.All() {
			if strings.EqualFold(entry.Alias, config.CatalogNameOfficial) {
				continue
			}
			if ctxIdx.CheckAllowed(entry.Alias) == nil {
				allowed = append(allowed, entry.Alias)
			}
		}
		if len(allowed) == 0 {
			allowed = []string{denyAllCatalogSentinel}
		}
		return catalogindex.WithIndex(ctx, ctxIdx.WithAllowed(allowed)), true
	}

	if reordered := prioritizeNonOfficialCatalogs(ctxIdx, cfg); reordered != nil {
		return catalogindex.WithIndex(ctx, reordered), true
	}
	return ctx, true
}

func prioritizeNonOfficialCatalogs(baseIdx *catalogindex.Index, cfg *config.Config) *catalogindex.Index {
	var nonOfficial []config.CatalogConfig
	var officialEntries []config.CatalogConfig
	seenAliases := make(map[string]bool)

	appendIdentity := func(id catalogindex.CatalogIdentity) {
		catCfg, ok := catalogConfigFromIdentity(id)
		if !ok {
			return
		}
		if aliasKey := strings.ToLower(id.Alias); aliasKey != "" {
			if seenAliases[aliasKey] {
				return
			}
			seenAliases[aliasKey] = true
		}
		if strings.EqualFold(id.Alias, config.CatalogNameOfficial) {
			officialEntries = append(officialEntries, catCfg)
			return
		}
		nonOfficial = append(nonOfficial, catCfg)
	}

	for _, id := range baseIdx.All() {
		appendIdentity(id)
	}
	for _, id := range catalogindex.FromConfig(cfg).All() {
		appendIdentity(id)
	}

	combined := make([]config.CatalogConfig, 0, len(nonOfficial)+len(officialEntries))
	combined = append(combined, nonOfficial...)
	combined = append(combined, officialEntries...)
	if len(combined) == 0 {
		return nil
	}
	return catalogindex.FromConfig(&config.Config{Catalogs: combined})
}

func catalogConfigFromIdentity(id catalogindex.CatalogIdentity) (config.CatalogConfig, bool) {
	if id.IsZero() {
		return config.CatalogConfig{}, false
	}
	if id.IsLocal() {
		return config.CatalogConfig{
			Name: id.Alias,
			Type: config.CatalogTypeFilesystem,
			Path: id.Canonical,
		}, true
	}
	return config.CatalogConfig{
		Name: id.Alias,
		Type: config.CatalogTypeOCI,
		URL:  "oci://" + id.Canonical,
	}, true
}

func isExcludedOfficialCacheHit(ctx context.Context, excludeOfficial bool, res plugin.FetchResult) bool {
	if !excludeOfficial {
		return false
	}
	if strings.EqualFold(res.Catalog, config.CatalogNameOfficial) || plugin.IsOfficialCatalogCachePath(res.Path) {
		return true
	}
	if id, ok := catalogindex.FromConfig(config.FromContext(ctx)).IdentityForAlias(config.CatalogNameOfficial); ok && id.RegistryHash() != "" {
		return strings.Contains(strings.ReplaceAll(res.Path, "\\", "/"), "/"+id.RegistryHash()+"/")
	}
	return false
}

func (o *Options) descriptorCache() *plugin.DescriptorCache {
	binName := o.BinaryName
	if binName == "" {
		binName = settings.CliBinaryName
	}
	return plugin.NewDescriptorCache(
		filepath.Join(settings.CacheDirFor(binName), paths.ProviderSchemaCacheDirName),
		0,
	)
}

func enrichSummaryFromDescriptor(summary *Summary, desc *provider.Descriptor) {
	if desc == nil {
		return
	}
	if desc.Version != nil {
		summary.Version = desc.Version.String()
	}
	if desc.DisplayName != "" {
		summary.DisplayName = desc.DisplayName
	}
	if desc.Description != "" {
		summary.Description = desc.Description
	}
	if desc.Category != "" {
		summary.Category = desc.Category
	}
	if len(desc.Capabilities) > 0 {
		summary.Capabilities = strings.Join(CapabilitiesToStrings(desc.Capabilities), ", ")
	}
	summary.Deprecated = desc.IsDeprecated
	summary.Beta = desc.Beta
}

func (o *Options) filterSummaries(summaries []Summary) []Summary {
	if o.Capability == "" && o.Category == "" {
		return summaries
	}
	filtered := make([]Summary, 0, len(summaries))
	for _, s := range summaries {
		if o.Capability != "" && !summaryHasCapability(s.Capabilities, o.Capability) {
			continue
		}
		if o.Category != "" && !strings.EqualFold(s.Category, o.Category) {
			continue
		}
		filtered = append(filtered, s)
	}
	return filtered
}

func summaryHasCapability(capabilitiesCSV, target string) bool {
	if capabilitiesCSV == "" || target == "" {
		return false
	}
	for _, part := range strings.Split(capabilitiesCSV, ",") {
		if strings.EqualFold(strings.TrimSpace(part), target) {
			return true
		}
	}
	return false
}

var providerListColumnOrder = []string{"name", "version", "source", "description"}

var providerListColumnHints = map[string]tui.ColumnHint{
	"name":         {DisplayName: "Name", MaxWidth: 48, Priority: 20, Required: true},
	"source":       {DisplayName: "Source", MaxWidth: 10, Priority: 14},
	"version":      {DisplayName: "Version", MaxWidth: 12, Priority: 10},
	"description":  {DisplayName: "Description", MaxWidth: 28, Priority: 8, Flex: true},
	"displayName":  {Hidden: true},
	"category":     {Hidden: true},
	"capabilities": {Hidden: true},
	"deprecated":   {Hidden: true},
	"beta":         {Hidden: true},
}

// writeOutput writes the provider list output using kvx with the array display schema.
func (o *Options) writeOutput(ctx context.Context, data any) error {
	// Use the shared kvx output infrastructure with display schema for rich TUI rendering
	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(o.CliParams.NoColor),
		kvx.WithOutputAppName(o.BinaryName+" get provider"),
		kvx.WithOutputDisplaySchemaJSON(providerSchemaJSON),
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputColumnOrder(providerListColumnOrder),
		kvx.WithOutputColumnHints(providerListColumnHints),
	)

	return cmdutil.WriteKvxResult(kvxOpts, data)
}

// writeDetailOutput writes single-provider or single-operation details using kvx
// without hiding detail fields (capabilities, deprecated, category, etc.).
func (o *Options) writeDetailOutput(ctx context.Context, data any) error {
	var detailSchema []byte
	if o.shouldFormatDetailCard() {
		detailSchema = providerDetailSchemaJSON
	}
	return o.writeDetailOutputWithSchema(ctx, data, detailSchema)
}

func (o *Options) writeDetailOutputWithSchema(ctx context.Context, data any, schemaJSON []byte) error {
	ioStreams := o.IOStreams
	if ioStreams == nil {
		if w := writer.FromContext(ctx); w != nil {
			ioStreams = w.IOStreams()
		}
	}
	if ioStreams == nil || ioStreams.Out == nil {
		return nil
	}
	binName := o.BinaryName
	if binName == "" {
		binName = settings.CliBinaryName
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	opts := []kvx.OutputOption{
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(binName + " get provider"),
		kvx.WithIOStreams(ioStreams),
	}
	if len(schemaJSON) > 0 && o.Expression == "" {
		opts = append(opts, kvx.WithOutputDisplaySchemaJSON(schemaJSON))
	}
	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags, opts...)
	w := writer.FromContext(ctx)
	isQuiet := (o.CliParams != nil && o.CliParams.IsQuiet) || (w != nil && w.IsQuiet())
	if isQuiet && !kvx.IsStructuredFormat(kvxOpts.Format) && kvxOpts.Expression == "" {
		return nil
	}

	return cmdutil.WriteKvxResult(kvxOpts, data)
}
