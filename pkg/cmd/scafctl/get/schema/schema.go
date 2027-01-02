// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

// Package schema implements the 'get schema' command for generating UI-ready
// JSON Schema documents from solution parameters.
package schema

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/loader"
	"github.com/oakwood-commons/scafctl/pkg/catalog"
	"github.com/oakwood-commons/scafctl/pkg/catalog/catalogindex"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/fs"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/provider"
	"github.com/oakwood-commons/scafctl/pkg/schema/formschema"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/solution"
	"github.com/oakwood-commons/scafctl/pkg/solution/load"
	"github.com/oakwood-commons/scafctl/pkg/solution/prepare"
	"github.com/oakwood-commons/scafctl/pkg/solution/source"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// Options holds configuration for the 'get schema' command.
type Options struct {
	IOStreams    *terminal.IOStreams
	CliParams    *settings.Run
	BinaryName   string
	File         string
	Dir          string
	Action       string
	OverrideFile string
	OutputFile   string
	Catalog      string
	NoCache      bool
	All          bool

	// kvx output integration (-o/--output, -i/--interactive, -e/--expression, -w/--where)
	flags.KvxOutputFlags

	// loader overrides solution loading; tests inject a fake.
	loader load.Loader
}

// CommandSchema creates the canonical 'get schema' subcommand.
func CommandSchema(cliParams *settings.Run, ioStreams *terminal.IOStreams, path string) *cobra.Command {
	options := &Options{
		CliParams: cliParams,
		IOStreams: ioStreams,
	}

	binName := settings.CliBinaryName
	var cmdPrefix []string
	if cliParams != nil {
		if cliParams.BinaryName != "" {
			binName = cliParams.BinaryName
		}
		cmdPrefix = cliParams.CommandPrefix
	}
	if binName == settings.CliBinaryName && (cliParams == nil || cliParams.BinaryName == "") {
		if prefix := strings.SplitN(path, "/", 2)[0]; prefix != "" && prefix != "get" {
			binName = prefix
		}
	}
	invPrefix := settings.InvocationPrefix(binName, cmdPrefix)
	options.BinaryName = binName

	cCmd := &cobra.Command{
		Use:     "schema [name[@version] | .]",
		Aliases: []string{"schemas"},
		Short:   "Generate parameter UI JSON Schema from a solution",
		Long: cmdutil.ReplaceBinaryName(heredoc.Docf(`
			Generate a JSON Schema (Draft 2020-12) describing a solution's user-supplied
			parameters, suitable for dynamic workflow forms in orchestrators and UIs
			(such as Red Hat Developer Hub Orchestrator, Backstage, react-jsonschema-form,
			and interactive kvx forms).

			Parameters can be loaded from a local file (-f/--file, '-' for stdin), a
			directory ('.'), a catalog/remote/URL reference, or auto-discovered from the
			current working directory. Pass -a/--action to scope the schema to a single
			workflow action entrypoint and its transitive resolver dependencies.

			Pass --override-file to deep-merge UI extensions (ui:widget, ui:order,
			ui:hidden, ui:description, ui:props, ui:options) or property-level schema
			overrides from a JSON or YAML file.

			By default (-o auto), '%[1]s get schema' emits YAML. Use -o json for JSON,
			--output-file to write directly to disk, -i/--interactive to explore in the
			kvx TUI, or -e/--expression to project subtrees or scalar values.
		`, invPrefix), invPrefix),
		Example: heredoc.Docf(`
			# Auto-discover a local solution and output parameter schema as YAML
			$ %[1]s get schema

			# Generate parameter JSON Schema from a solution file
			$ %[1]s get schema -f ./solution.yaml -o json

			# Scope schema to a single workflow action entrypoint
			$ %[1]s get schema -f ./solution.yaml --action deploy -o json

			# Deep-merge UI widget and ordering overrides
			$ %[1]s get schema -f ./solution.yaml --override-file ./overrides.yaml -o json

			# Inspect a catalog solution's parameter schema
			$ %[1]s get schema my-solution@1.0.0 -o json

			# Project required parameter names as bare plain-text lines
			$ %[1]s get schema -f ./solution.yaml -e '_.required'

			# Write JSON Schema directly to a file
			$ %[1]s get schema -f ./solution.yaml -o json --output-file ./params.schema.json
		`, invPrefix),
		Args:         cobra.MaximumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			baseCtx := context.Background()
			if cmd != nil && cmd.Context() != nil {
				baseCtx = cmd.Context()
			}
			ctx := baseCtx
			if cliParams != nil {
				ctx = settings.IntoContext(ctx, cliParams)
			}
			if lgr := logger.FromContext(baseCtx); lgr != nil {
				ctx = logger.WithLogger(ctx, lgr)
			}

			bin := binName
			var prefix []string
			if cliParams != nil {
				if cliParams.BinaryName != "" {
					bin = cliParams.BinaryName
				}
				prefix = cliParams.CommandPrefix
			}
			effectivePrefix := settings.InvocationPrefix(bin, prefix)

			runOpts := *options
			runOpts.IOStreams = ioStreams
			runOpts.CliParams = cliParams
			runOpts.BinaryName = bin
			runOpts.AppName = effectivePrefix + " get schema"
			runOpts.Dir = ""
			if cmd != nil {
				runOpts.FormatExplicit = cmd.Flags().Changed("output")
			}

			w := writer.FromContext(ctx)
			if w == nil && ioStreams != nil {
				p := cliParams
				if p == nil {
					p = settings.NewCliParams()
				}
				w = writer.New(ioStreams, p)
				ctx = writer.WithWriter(ctx, w)
			}

			cmdUsage := effectivePrefix + " get schema"
			if _, err := source.ValidateFileFlagPositional(runOpts.File, cmdUsage); err != nil {
				if w != nil {
					w.Errorf("%v", err)
				}
				return exitcode.WithCode(err, exitcode.InvalidInput)
			}

			if len(args) > 0 {
				if runOpts.File != "" {
					if w != nil {
						w.Errorf("%v", source.ErrFileAndPositional)
					}
					return exitcode.WithCode(source.ErrFileAndPositional, exitcode.InvalidInput)
				}

				isDir, absTarget, dirErr := cmdutil.ResolveDirectoryTarget(ctx, args[0], runOpts.Catalog)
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
					runOpts.Dir = absTarget
				} else {
					if _, err := source.ValidatePositionalRef(args[0], runOpts.File, cmdUsage); err != nil {
						if w != nil {
							w.Errorf("%v", err)
						}
						return exitcode.WithCode(err, exitcode.InvalidInput)
					}
					runOpts.File = args[0]
				}
			}

			isBareInvocation := len(args) == 0 &&
				runOpts.File == "" &&
				runOpts.Dir == "" &&
				runOpts.Action == "" &&
				runOpts.OverrideFile == "" &&
				runOpts.OutputFile == "" &&
				runOpts.Catalog == "" &&
				!runOpts.NoCache &&
				!runOpts.All &&
				!runOpts.FormatExplicit &&
				!runOpts.Interactive &&
				runOpts.Expression == "" &&
				runOpts.Where == ""

			return runOpts.Run(ctx, cmd, isBareInvocation)
		},
	}

	cCmd.Flags().StringVarP(&options.File, "file", "f", "", "Local path to the solution file (or '-' for stdin)")
	cCmd.Flags().StringVarP(&options.Action, "action", "a", "", "Scope parameter schema to a single workflow action (by name or alias)")
	cCmd.Flags().StringVar(&options.OverrideFile, "override-file", "", "Path to a JSON or YAML override file to deep-merge into the schema")
	cCmd.Flags().StringVar(&options.OutputFile, "output-file", "", "Output file path (default: stdout)")
	flags.AddCatalogFlag(cCmd, &options.Catalog)
	cCmd.Flags().BoolVar(&options.NoCache, "no-cache", false, "Bypass the artifact cache and fetch directly from the catalog")
	cCmd.Flags().BoolVar(&options.All, "all", false, "Include internal actions and internal parameters")
	flags.AddKvxOutputFlagsToStruct(cCmd, &options.KvxOutputFlags)

	return cCmd
}

// Run loads the target solution, generates the parameter UI schema, applies
// optional overrides, and renders the output.
func (o *Options) Run(ctx context.Context, cmd *cobra.Command, showHelpOnMissingAutoDiscover bool) error {
	if ctx == nil {
		ctx = context.Background()
	}
	w := writer.FromContext(ctx)
	if w == nil && o.IOStreams != nil {
		p := o.CliParams
		if p == nil {
			p = settings.NewCliParams()
		}
		w = writer.New(o.IOStreams, p)
		ctx = writer.WithWriter(ctx, w)
	}

	fail := func(err error, code int) error {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, code)
	}

	if err := flags.ValidateKvxOutputFormat(o.Output); err != nil {
		return fail(err, exitcode.InvalidInput)
	}

	if o.OutputFile != "" {
		if o.Interactive {
			return fail(errors.New("cannot use --output-file with -i/--interactive"), exitcode.InvalidInput)
		}
		if strings.EqualFold(o.Output, string(kvx.OutputFormatQuiet)) {
			return fail(errors.New("cannot use --output-file with -o quiet"), exitcode.InvalidInput)
		}
	}

	var overrides map[string]any
	if o.OverrideFile != "" {
		var err error
		overrides, err = formschema.LoadOverrideFile(ctx, o.OverrideFile)
		if err != nil {
			code := exitcode.InvalidInput
			if existing := exitcode.GetCode(err); existing != exitcode.GeneralError {
				code = existing
			}
			return fail(err, code)
		}
	}

	callerCtx := ctx
	solCtx := ctx
	if o.Dir != "" {
		solCtx = provider.WithWorkingDirectory(ctx, o.Dir)
	}

	sol, err := o.loadSolution(solCtx, callerCtx)
	if err != nil {
		if showHelpOnMissingAutoDiscover && cmd != nil && errors.Is(err, load.ErrNoSolutionFound) && !load.HasSkippedFiles(err) {
			return cmd.Help()
		}
		code := prepare.ErrorExitCode(err)
		if existing := exitcode.GetCode(err); existing != exitcode.GeneralError {
			code = existing
		}
		return fail(err, code)
	}

	bin := o.binaryName()
	invPrefix := settings.InvocationPrefix(bin, settings.CommandPrefixFromContext(ctx))

	schemaOpts := []formschema.Option{
		formschema.WithBinaryName(invPrefix),
	}
	if o.Action != "" {
		schemaOpts = append(schemaOpts, formschema.WithAction(o.Action))
	}
	if o.All {
		schemaOpts = append(schemaOpts, formschema.WithIncludeInternal(true))
	}
	if len(overrides) > 0 {
		schemaOpts = append(schemaOpts, formschema.WithOverrides(overrides))
	}

	schemaMap, err := formschema.FromSolution(solCtx, sol, schemaOpts...)
	if err != nil {
		return fail(err, exitcode.InvalidInput)
	}

	return o.writeSchemaOutput(ctx, w, invPrefix, schemaMap)
}

func (o *Options) writeSchemaOutput(ctx context.Context, w *writer.Writer, invPrefix string, schemaMap map[string]any) error {
	noColor := o.CliParams != nil && o.CliParams.NoColor
	appName := o.AppName
	if appName == "" {
		appName = invPrefix + " get schema"
	}

	if o.OutputFile != "" {
		var buf bytes.Buffer
		bufStreams := &terminal.IOStreams{
			Out:    &buf,
			ErrOut: io.Discard,
		}
		defaultFileFormat := kvx.OutputFormatYAML
		if strings.HasSuffix(strings.ToLower(o.OutputFile), ".json") {
			defaultFileFormat = kvx.OutputFormatJSON
		}
		fileFlags := o.KvxOutputFlags
		if !fileFlags.FormatExplicit && (fileFlags.Output == "" || fileFlags.Output == string(kvx.OutputFormatAuto)) &&
			fileFlags.Expression == "" && fileFlags.Where == "" {
			fileFlags.Output = string(defaultFileFormat)
		}
		kvxOpts := flags.ToKvxOutputOptions(&fileFlags,
			kvx.WithOutputContext(ctx),
			kvx.WithOutputNoColor(true),
			kvx.WithOutputAppName(appName),
			kvx.WithIOStreams(bufStreams),
		)
		if err := renderSchemaKvx(ctx, kvxOpts, fileFlags.FormatExplicit, defaultFileFormat, schemaMap); err != nil {
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.GeneralError)
		}

		outPath := o.OutputFile
		if resolved, err := provider.AbsFromContext(ctx, o.OutputFile); err == nil {
			outPath = resolved
		}
		if err := fs.WriteFileAtomic(outPath, buf.Bytes(), 0o600); err != nil {
			wrapped := fmt.Errorf("writing schema to %s: %w", o.OutputFile, err)
			if w != nil {
				w.Errorf("%v", wrapped)
			}
			return exitcode.WithCode(wrapped, exitcode.GeneralError)
		}
		if w != nil {
			w.Successf("Schema written to %s", o.OutputFile)
		}
		return nil
	}

	if o.IOStreams == nil {
		return errors.New("output streams not initialized")
	}

	kvxOpts := flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithIOStreams(o.IOStreams),
	)
	if err := renderSchemaKvx(ctx, kvxOpts, o.FormatExplicit, kvx.OutputFormatYAML, schemaMap); err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		code := exitcode.GeneralError
		if o.Interactive && !kvx.IsTerminal(o.IOStreams.Out) {
			code = exitcode.InvalidInput
		}
		return exitcode.WithCode(err, code)
	}
	return nil
}

// renderSchemaKvx writes schemaMap via kvx, defaulting implicit -o auto to
// defaultMapFormat (YAML on stdout, JSON for *.json --output-file) for
// structured object and non-scalar array documents while preserving bare
// plain-text emission for scalar and scalar-slice -e projections.
func renderSchemaKvx(
	ctx context.Context,
	kvxOpts *kvx.OutputOptions,
	formatExplicit bool,
	defaultMapFormat kvx.OutputFormat,
	schemaMap map[string]any,
) error {
	if kvx.IsQuietFormat(kvxOpts.Format) {
		return nil
	}

	if kvx.IsAutoFormat(kvxOpts.Format) && !kvxOpts.Interactive {
		if kvxOpts.Expression == "" && kvxOpts.Where == "" {
			if !formatExplicit {
				copied := *kvxOpts
				copied.Format = defaultMapFormat
				return cmdutil.WriteKvxResult(&copied, schemaMap)
			}
			return cmdutil.WriteKvxResult(kvxOpts, schemaMap)
		}

		// When -e/-w is set with implicit -o auto, evaluate first: scalar and
		// scalar-slice projections emit bare plain text via WriteKvxResult, while
		// non-scalar object/array subtrees render cleanly in defaultMapFormat.
		if !formatExplicit {
			normData, err := loader.NormalizeValue(schemaMap)
			if err != nil {
				return err
			}
			evaluated := normData
			if kvxOpts.Where != "" {
				if slice, ok := evaluated.([]any); ok {
					evaluated, err = kvx.FilterSliceWhere(kvxOpts.Where, slice, nil)
					if err != nil {
						return err
					}
				}
			}
			if kvxOpts.Expression != "" {
				evalCtx := ctx
				if evalCtx == nil {
					evalCtx = context.Background()
				}
				evaluated, err = kvx.EvaluateExpression(evalCtx, kvxOpts.Expression, evaluated)
				if err != nil {
					return fmt.Errorf("expression evaluation failed: %w", err)
				}
			}

			copied := *kvxOpts
			copied.Expression = ""
			copied.Where = ""
			if !cmdutil.IsPlainScalarOrSlice(evaluated, defaultMapFormat != kvx.OutputFormatJSON) {
				copied.Format = defaultMapFormat
			}
			return cmdutil.WriteKvxResult(&copied, evaluated)
		}
	}

	return cmdutil.WriteKvxResult(kvxOpts, schemaMap)
}

func (o *Options) binaryName() string {
	if o.BinaryName != "" {
		return o.BinaryName
	}
	if o.CliParams != nil && o.CliParams.BinaryName != "" {
		return o.CliParams.BinaryName
	}
	return settings.CliBinaryName
}

func (o *Options) stdin() io.Reader {
	if o.IOStreams == nil || o.IOStreams.In == nil {
		return nil
	}
	return o.IOStreams.In
}

func (o *Options) loadSolution(ctx, noticeCtx context.Context) (*solution.Solution, error) {
	ldr, c, err := o.selectSource(ctx)
	if err != nil {
		return nil, err
	}
	load.ReportSource(ctx, c)

	ms, err := ldr.Load(ctx, c)
	if err != nil {
		return nil, err
	}
	load.ReportDiscovery(ctx, ms)
	if o.Action == "" && !kvx.IsQuietFormat(kvx.OutputFormat(o.Output)) {
		load.ReportDiscoveryNotice(noticeCtx, ms.Discovery)
	}
	return ms.Solution, nil
}

func (o *Options) selectSource(ctx context.Context) (load.Loader, source.Classification, error) {
	if o.loader != nil {
		c, err := source.Classify(o.File, source.WithCatalog(o.Catalog))
		return o.loader, c, err
	}

	discoveryMode := settings.DiscoveryModeResolver
	if o.Action != "" {
		discoveryMode = settings.DiscoveryModeAction
	}

	lgr := *logger.FromContext(ctx)
	routerOpts := load.CLIRouterOptions(o.stdin(), o.NoCache, discoveryMode)
	if o.File == "" && o.Catalog == "" && !load.HasExplicitWorkingDirectory(ctx) {
		routerOpts = append(routerOpts, load.WithDiscoverOptions(load.WithWalkParents(true)))
	}
	if o.Catalog != "" && catalog.LooksLikeCatalogURL(o.Catalog) {
		routerOpts = append(routerOpts, load.WithCatalog(
			cmdutil.NewURLFallbackCatalogAliases(catalogindex.FromContext(ctx)),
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
