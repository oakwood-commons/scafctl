// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package solution

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	provdetail "github.com/oakwood-commons/scafctl/pkg/provider/detail"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/inspect"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// CmdOptionsVersion holds configuration for the 'get solution' command.
type CmdOptionsVersion struct {
	IOStreams  *terminal.IOStreams
	CliParams  *settings.Run
	BinaryName string
	File       string
	Dir        string
	Catalog    string
	NoCache    bool
	Local      bool
	Usage      bool
	Action     string
	All        bool

	// kvx output integration (-o/--output, -i/--interactive, -e/--expression, -w/--where)
	flags.KvxOutputFlags

	// loader overrides solution loading; tests inject a fake.
	loader load.Loader
}

// CommandSolution creates the 'get solution' subcommand.
func CommandSolution(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	options := &CmdOptionsVersion{}

	binName := settings.CliBinaryName
	if cliParams != nil && cliParams.BinaryName != "" {
		binName = cliParams.BinaryName
	} else if prefix := strings.SplitN(path, "/", 2)[0]; prefix != "" && prefix != "get" {
		binName = prefix
	}

	cCmd := &cobra.Command{
		Use:     "solution [name[@version] | .]",
		Aliases: []string{"solutions", "sol", "sols", "s"},
		Short:   fmt.Sprintf("List or get %s solutions", binName),
		Long: strings.ReplaceAll(heredoc.Doc(`
			List solutions from the catalog or inspect a specific solution's structure and usage.

			Without arguments or target flags, lists solutions from the local catalog,
			default catalog, and official catalog fallback. Use -i/--interactive to
			browse solutions in the kvx TUI, or -c/--catalog to list from a single catalog.

			With a target -- a catalog name, '.' (or a directory path) to auto-discover
			a local solution, --local, or -f/--file -- inspects the solution's structure
			(metadata, resolvers, actions, file dependencies, and run command) in any
			kvx output format (table, JSON, YAML, tree, mermaid, interactive).

			Add --usage to render the consumer-facing usage view: synopsis, examples,
			parameters (with types, non-empty defaults, and discovered allowed values),
			and the exact command and scoped parameters for each entrypoint action. Pass
			-a/--action with --usage to drill into full parameter details for a single
			workflow action, or --all to include internal actions and parameters.
		`), settings.CliBinaryName, binName),
		Example: heredoc.Docf(`
			# List all solutions in the catalog
			$ %[1]s get solutions

			# Browse catalog solutions interactively
			$ %[1]s get solutions -i

			# Inspect the solution in the current directory
			$ %[1]s get solution .

			# Auto-discover and inspect a local solution via --local
			$ %[1]s get solution --local

			# How do I run this solution? (consumer usage view)
			$ %[1]s get solution . --usage
			$ %[1]s get solution -f ./solution.yaml --usage

			# Drill into full parameter details for a single action
			$ %[1]s get solution my-solution --usage -a deploy

			# Include internal helper actions and internal parameters
			$ %[1]s get solution my-solution --usage --all

			# Inspect a specific solution from the catalog
			$ %[1]s get solution my-solution
			$ %[1]s get solution my-solution@1.0.0 -o json

			# Filter resolvers with a CEL expression and where clause
			$ %[1]s get solution -f ./solution.yaml -o json -e '_.resolvers' -w '_.conditional'

			# Tree view of solution structure
			$ %[1]s get solution . -o tree
		`, binName),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cCmd *cobra.Command, args []string) error {
			ctx := settings.IntoContext(cCmd.Context(), cliParams)

			lgr := logger.FromContext(ctx)
			lgr.V(3).Info("Solution command invoked")

			bin := binName
			if cliParams != nil && cliParams.BinaryName != "" {
				bin = cliParams.BinaryName
			}

			options.IOStreams = ioStreams
			options.CliParams = cliParams
			options.BinaryName = bin
			options.AppName = bin
			options.Dir = ""

			w := writer.FromContext(ctx)
			if w == nil && ioStreams != nil {
				w = writer.New(ioStreams, cliParams)
				ctx = writer.WithWriter(ctx, w)
			}

			cmdUsage := bin + " get solution"
			if options.Local {
				switch {
				case options.File != "":
					err := fmt.Errorf("cannot use both --local and -f/--file")
					if w != nil {
						w.Errorf("%v", err)
					}
					return exitcode.WithCode(err, exitcode.InvalidInput)
				case len(args) > 0:
					err := fmt.Errorf("cannot use both --local and a positional argument")
					if w != nil {
						w.Errorf("%v", err)
					}
					return exitcode.WithCode(err, exitcode.InvalidInput)
				case options.Catalog != "":
					err := fmt.Errorf("cannot use both --local and -c/--catalog")
					if w != nil {
						w.Errorf("%v", err)
					}
					return exitcode.WithCode(err, exitcode.InvalidInput)
				}
			}

			if _, err := source.ValidateFileFlagPositional(options.File, cmdUsage); err != nil {
				if w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			if len(args) > 0 {
				if options.File != "" {
					if w != nil {
						w.Errorf("%v", source.ErrFileAndPositional)
					}
					return exitcode.WithCode(source.ErrFileAndPositional, exitcode.InvalidInput)
				}

				isDir, absTarget, dirErr := resolveDirectoryTarget(ctx, args[0], options.Catalog)
				if dirErr != nil {
					if w != nil {
						w.Errorf("%v", dirErr)
					}
					code := exitcode.InvalidInput
					if existing := exitcode.GetCode(dirErr); existing != exitcode.GeneralError {
						code = existing
					}
					return exitcode.WithCode(dirErr, code)
				}
				if isDir {
					options.Dir = absTarget
				} else {
					if _, err := source.ValidatePositionalRef(args[0], options.File, cmdUsage); err != nil {
						if w != nil {
							w.Errorf("%v", err)
						}
						return exitcode.WithCode(err, exitcode.InvalidInput)
					}
					options.File = args[0]
				}
			}

			if len(args) == 0 && options.File == "" && options.Dir == "" && !options.Local && !options.Usage && !options.All && options.Action == "" {
				return options.ListSolutions(ctx)
			}

			return options.GetSolution(ctx)
		},
		SilenceUsage: true,
	}

	cCmd.Flags().StringVarP(&options.File, "file", "f", "", "Local path to the solution file (or '-' for stdin)")
	flags.AddCatalogFlag(cCmd, &options.Catalog)
	cCmd.Flags().BoolVar(&options.NoCache, "no-cache", false, "Bypass the artifact cache and fetch directly from the catalog")
	cCmd.Flags().BoolVar(&options.Local, "local", false, "Auto-discover and inspect a solution from the current directory")
	cCmd.Flags().BoolVar(&options.Usage, "usage", false, "Show the user-facing usage view (synopsis, parameters, and how to run each action)")
	cCmd.Flags().StringVarP(&options.Action, "action", "a", "", "Scope the --usage view to a single workflow action (by name or alias)")
	cCmd.Flags().BoolVar(&options.All, "all", false, "Include internal actions and internal parameters")
	flags.AddKvxOutputFlagsToStruct(cCmd, &options.KvxOutputFlags)

	return cCmd
}

// resolveDirectoryTarget checks whether positional arg syntactically classifies
// as a local filesystem path ('.', '..', './dir', '/abs/dir', 'sub/dir', 'dir/')
// and resolves to an existing directory on disk. Bare single-segment names
// classify as KindBareName and are never hijacked by same-named CWD folders.
func resolveDirectoryTarget(ctx context.Context, arg, catalogFlag string) (bool, string, error) {
	c, classifyErr := source.Classify(arg)
	if classifyErr == nil && c.Kind == source.KindLocalFile {
		isExplicitDir := arg == "." || arg == ".." || strings.HasSuffix(arg, "/") || strings.HasSuffix(arg, "\\")
		absTarget, absErr := provider.AbsFromContext(ctx, arg)
		switch {
		case absErr != nil && isExplicitDir:
			return false, "", absErr
		case absErr == nil:
			info, statErr := os.Stat(absTarget)
			switch {
			case statErr != nil && isExplicitDir:
				return false, "", exitcode.WithCode(statErr, exitcode.FileNotFound)
			case statErr == nil && info.IsDir():
				if catalogFlag != "" {
					return false, "", fmt.Errorf("--catalog cannot be used with local directory target %q", arg)
				}
				return true, absTarget, nil
			}
		}
	}
	return false, "", nil
}

// binaryName returns the configured embedder binary name or the default CLI name.
func (o *CmdOptionsVersion) binaryName() string {
	if o.BinaryName != "" {
		return o.BinaryName
	}
	if o.CliParams != nil && o.CliParams.BinaryName != "" {
		return o.CliParams.BinaryName
	}
	return settings.CliBinaryName
}

// stdin returns the command's stdin reader, or nil when unset.
func (o *CmdOptionsVersion) stdin() io.Reader {
	if o.IOStreams == nil || o.IOStreams.In == nil {
		return nil
	}
	return o.IOStreams.In
}

// GetSolution loads the solution named by --file, a directory target, a
// positional reference, or auto-discovery and renders its structure or usage view.
func (o *CmdOptionsVersion) GetSolution(ctx context.Context) error {
	w := writer.FromContext(ctx)
	if w == nil && o.IOStreams != nil {
		w = writer.New(o.IOStreams, o.CliParams)
		ctx = writer.WithWriter(ctx, w)
	}

	if o.Action != "" && !o.Usage {
		err := fmt.Errorf("cannot use -a/--action without --usage")
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if err := flags.ValidateKvxOutputFormat(o.Output); err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if o.Dir != "" {
		ctx = provider.WithWorkingDirectory(ctx, o.Dir)
	}

	sol, err := o.loadSolution(ctx)
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		code := prepare.ErrorExitCode(err)
		if existing := exitcode.GetCode(err); existing != exitcode.GeneralError {
			code = existing
		}
		return exitcode.WithCode(err, code)
	}

	bin := o.binaryName()
	invPrefix := settings.InvocationPrefix(bin, settings.CommandPrefixFromContext(ctx))
	noColor := o.CliParams != nil && o.CliParams.NoColor
	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(invPrefix+" get solution"),
		kvx.WithIOStreams(o.IOStreams),
	)

	var runCmdOpts []inspect.RunCommandOption
	if o.Catalog != "" {
		runCmdOpts = append(runCmdOpts, inspect.WithCatalog(o.Catalog))
	}
	if o.All {
		runCmdOpts = append(runCmdOpts, inspect.WithIncludeInternal(true))
	}
	if o.Action != "" {
		runCmdOpts = append(runCmdOpts, inspect.WithAction(o.Action))
	}

	if o.Usage {
		usage, uErr := inspect.BuildUsage(ctx, sol, o.File, invPrefix, runCmdOpts...)
		if uErr != nil {
			if w != nil {
				w.Errorf("%v", uErr)
			}
			return exitcode.WithCode(uErr, exitcode.InvalidInput)
		}
		if (o.Output == "" || o.Output == "auto") && !o.Interactive && o.Expression == "" && o.Where == "" {
			return renderUsageText(w, usage)
		}
		if writeErr := kvxOpts.Write(usage); writeErr != nil {
			if w != nil {
				w.Errorf("%v", writeErr)
			}
			return exitcode.WithCode(writeErr, exitcode.GeneralError)
		}
		return nil
	}

	exp := inspect.BuildSolutionExplanation(sol)
	result := buildInspectResult(exp, sol, o.File, invPrefix, runCmdOpts...)
	if writeErr := kvxOpts.Write(result); writeErr != nil {
		if w != nil {
			w.Errorf("%v", writeErr)
		}
		return exitcode.WithCode(writeErr, exitcode.GeneralError)
	}
	return nil
}

// loadSolution loads the solution from file, stdin, URL, catalog, or auto-discovery.
func (o *CmdOptionsVersion) loadSolution(ctx context.Context) (*solution.Solution, error) {
	loader, c, err := o.selectSource(ctx)
	if err != nil {
		return nil, err
	}
	load.ReportSource(ctx, c)

	ms, err := loader.Load(ctx, c)
	if err != nil {
		return nil, err
	}
	load.ReportDiscovery(ctx, ms)
	return ms.Solution, nil
}

// selectSource picks the solution source (-f or positional ref, else a
// discovered file) and the loader to load it with. An injected test loader
// receives the classified -f value as-is.
func (o *CmdOptionsVersion) selectSource(ctx context.Context) (load.Loader, source.Classification, error) {
	if o.loader != nil {
		c, err := source.Classify(o.File, source.WithCatalog(o.Catalog))
		return o.loader, c, err
	}

	lgr := *logger.FromContext(ctx)
	routerOpts := load.CLIRouterOptions(o.stdin(), o.NoCache, settings.DiscoveryModeDefault)
	if o.Catalog != "" && catalog.LooksLikeCatalogURL(o.Catalog) {
		routerOpts = append(routerOpts, load.WithCatalog(
			urlFallbackCatalogAliases{base: catalogindex.FromContext(ctx)},
			load.SolutionFetcherFromContext(ctx, lgr, load.WithOnDemandRemotes()),
		))
	}

	router := load.NewRouterFromContext(ctx, lgr, routerOpts...)

	sel, err := router.Select(ctx, o.File, nil, load.ArgsAreNames, source.WithCatalog(o.Catalog))
	if err != nil {
		return nil, source.Classification{}, err
	}
	return router.SelectionLoader(sel), sel.Source, nil
}

// urlFallbackCatalogAliases delegates to configured catalog aliases first and
// falls back to parsing registry URLs (such as oci://host/repo or host/repo)
// into canonical remote catalog identifiers when --catalog specifies a URL.
type urlFallbackCatalogAliases struct {
	base load.CatalogAliases
}

func (a urlFallbackCatalogAliases) AliasForRegistry(registry string) (string, bool) {
	if a.base != nil {
		return a.base.AliasForRegistry(registry)
	}
	return "", false
}

func (a urlFallbackCatalogAliases) RegistryForAlias(alias string) (string, bool) {
	if a.base != nil {
		if reg, ok := a.base.RegistryForAlias(alias); ok {
			return reg, true
		}
	}
	if strings.Contains(alias, "://") &&
		!strings.HasPrefix(alias, "oci://") &&
		!strings.HasPrefix(alias, "https://") &&
		!strings.HasPrefix(alias, "http://") {
		return "", false
	}
	if catalog.LooksLikeCatalogURL(alias) {
		registry, repository := catalog.ParseCatalogURL(alias)
		if registry != "" {
			return catalog.CanonicalRemoteCatalogID(registry, repository), true
		}
	}
	return "", false
}

// Result is the structured detail output for 'get solution <target>'.
type Result struct {
	Name         string `json:"name" yaml:"name"`
	DisplayName  string `json:"displayName,omitempty" yaml:"displayName,omitempty"`
	Version      string `json:"version" yaml:"version"`
	Description  string `json:"description,omitempty" yaml:"description,omitempty"`
	Category     string `json:"category,omitempty" yaml:"category,omitempty"`
	Path         string `json:"path,omitempty" yaml:"path,omitempty"`
	HasWorkflow  bool   `json:"hasWorkflow" yaml:"hasWorkflow"`
	HasResolvers bool   `json:"hasResolvers" yaml:"hasResolvers"`

	RunCommand string `json:"runCommand,omitempty" yaml:"runCommand,omitempty"`

	Resolvers []inspect.ResolverInfo `json:"resolvers,omitempty" yaml:"resolvers,omitempty"`
	Actions   []inspect.ActionInfo   `json:"actions,omitempty" yaml:"actions,omitempty"`
	Finally   []inspect.ActionInfo   `json:"finally,omitempty" yaml:"finally,omitempty"`

	Parameters []inspect.ParamInfo `json:"parameters,omitempty" yaml:"parameters,omitempty"`

	State *inspect.StateInfo `json:"state,omitempty" yaml:"state,omitempty"`

	Tags             []string                     `json:"tags,omitempty" yaml:"tags,omitempty"`
	Links            []inspect.LinkInfo           `json:"links,omitempty" yaml:"links,omitempty"`
	Maintainers      []inspect.MaintainerInfo     `json:"maintainers,omitempty" yaml:"maintainers,omitempty"`
	FileDependencies []inspect.FileDependencyInfo `json:"fileDependencies,omitempty" yaml:"fileDependencies,omitempty"`

	Catalog *inspect.CatalogInfo `json:"catalog,omitempty" yaml:"catalog,omitempty"`
}

func buildInspectResult(exp *inspect.SolutionExplanation, sol *solution.Solution, path, binaryName string, opts ...inspect.RunCommandOption) *Result {
	result := &Result{
		Name:             exp.Name,
		DisplayName:      exp.DisplayName,
		Version:          exp.Version,
		Description:      exp.Description,
		Category:         exp.Category,
		Path:             exp.Path,
		HasWorkflow:      sol.Spec.HasWorkflow(),
		HasResolvers:     sol.Spec.HasResolvers(),
		Resolvers:        exp.Resolvers,
		Actions:          exp.Actions,
		Finally:          exp.Finally,
		State:            exp.State,
		Tags:             exp.Tags,
		Links:            exp.Links,
		Maintainers:      exp.Maintainers,
		FileDependencies: exp.FileDependencies,
		Catalog:          exp.Catalog,
	}

	if cmdInfo, err := inspect.BuildRunCommand(sol, path, binaryName, opts...); err == nil {
		result.RunCommand = cmdInfo.Command
		result.Parameters = cmdInfo.Parameters
	}

	return result
}

// renderUsageText renders the usage view as human-friendly sectioned output.
// Used for the default (auto) non-interactive format when no CEL filter is active;
// structured formats and expression queries go through the kvx pipeline instead.
func renderUsageText(w *writer.Writer, u *inspect.UsageInfo) error {
	if w == nil {
		return nil
	}

	displayTitle := provdetail.SanitizeInlineText(u.Name)
	if u.DisplayName != "" {
		displayTitle = provdetail.SanitizeInlineText(u.DisplayName)
	}
	title := displayTitle
	if u.Version != "" {
		title = fmt.Sprintf("%s (%s)", displayTitle, provdetail.SanitizeInlineText(u.Version))
	}
	w.Plainlnf("%s", title)
	if synopsis := provdetail.SanitizeInlineText(u.Synopsis); synopsis != "" {
		w.Plainlnf("%s", synopsis)
	}
	if len(u.Tags) > 0 {
		tags := make([]string, 0, len(u.Tags))
		for _, t := range u.Tags {
			tags = append(tags, provdetail.SanitizeInlineText(t))
		}
		w.Plainlnf("Tags: %s", strings.Join(tags, ", "))
	}

	if details := provdetail.SanitizeMultilineText(u.Details); details != "" {
		w.Plainln("")
		for _, line := range strings.Split(strings.TrimRight(details, "\n"), "\n") {
			w.Plainlnf("%s", line)
		}
	}

	runLine := provdetail.SanitizeCommandText(u.Run)
	if runLine != "" {
		w.Plainln("")
		w.Plainlnf("Run: %s", runLine)
	}

	if len(u.Examples) > 0 {
		w.Plainln("")
		w.Plainln("EXAMPLES")
		for _, ex := range u.Examples {
			if desc := provdetail.SanitizeInlineText(ex.Description); desc != "" {
				w.Plainlnf("  # %s", desc)
			}
			if exCmd := provdetail.SanitizeCommandText(ex.Command); exCmd != "" {
				w.Plainlnf("  %s", exCmd)
			}
		}
	}

	if len(u.Params) > 0 {
		w.Plainln("")
		w.Plainln("PARAMETERS")
		for _, p := range u.Params {
			line := "  " + provdetail.SanitizeCommandText(p.Name)
			if pType := provdetail.SanitizeInlineText(p.Type); pType != "" {
				line += " (" + pType + ")"
			}
			if p.Required {
				line += " [required]"
			} else if defStr, ok := inspect.FormatParamDefault(p.Default); ok {
				if cleanDef := provdetail.SanitizeCommandText(defStr); cleanDef != "" {
					line += fmt.Sprintf(" [default: %s]", cleanDef)
				}
			}
			w.Plainlnf("%s", line)
			if desc := provdetail.SanitizeInlineText(p.Description); desc != "" {
				w.Plainlnf("      %s", desc)
			}
			if len(p.AllowedValues) > 0 {
				w.Plainlnf("      values: %s", joinAny(p.AllowedValues))
			}
			if exStr, ok := inspect.FormatParamDefault(p.Example); ok {
				if cleanEx := provdetail.SanitizeCommandText(exStr); cleanEx != "" {
					w.Plainlnf("      example: %s", cleanEx)
				}
			}
		}
	}

	if len(u.Actions) > 0 {
		w.Plainln("")
		w.Plainln("ACTIONS")
		for _, a := range u.Actions {
			name := "  " + provdetail.SanitizeInlineText(a.Name)
			if alias := provdetail.SanitizeInlineText(a.Alias); alias != "" {
				name += " (" + alias + ")"
			}
			if a.Default {
				name += " (default)"
			}
			if a.Internal {
				name += " [internal]"
			}
			w.Plainlnf("%s", name)
			if desc := provdetail.SanitizeInlineText(a.Description); desc != "" {
				w.Plainlnf("      %s", desc)
			}
			cmdLine := provdetail.SanitizeCommandText(a.Command)
			if cmdLine != "" && cmdLine != runLine {
				w.Plainlnf("      %s", cmdLine)
			}
			if len(a.Parameters) > 0 {
				params := make([]string, 0, len(a.Parameters))
				for _, pn := range a.Parameters {
					params = append(params, provdetail.SanitizeCommandText(pn))
				}
				w.Plainlnf("      parameters: %s", strings.Join(params, ", "))
			}
		}
	}

	if len(u.Links) > 0 {
		w.Plainln("")
		w.Plainln("LINKS")
		for _, l := range u.Links {
			lName := provdetail.SanitizeInlineText(l.Name)
			lURL := provdetail.SanitizeCommandText(l.URL)
			if lName != "" {
				w.Plainlnf("  %s: %s", lName, lURL)
			} else {
				w.Plainlnf("  %s", lURL)
			}
		}
	}

	return nil
}

// joinAny formats a slice of literal values as a sanitized comma-separated string.
func joinAny(vals []any) string {
	parts := make([]string, len(vals))
	for i, v := range vals {
		parts[i] = provdetail.SanitizeCommandText(fmt.Sprintf("%v", v))
	}
	return strings.Join(parts, ", ")
}
