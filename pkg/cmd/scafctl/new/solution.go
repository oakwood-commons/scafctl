// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package newcmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/cmdutil"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/examples"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/logger"
	"github.com/oakwood-commons/scafctl/pkg/scaffold"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

// SolutionScaffoldOutput represents the structured output of scaffolding a solution.
type SolutionScaffoldOutput struct {
	Name       string   `json:"name" yaml:"name" doc:"Solution name" maxLength:"60" example:"my-solution"`
	Filename   string   `json:"filename" yaml:"filename" doc:"Suggested filename" maxLength:"255" example:"./my-solution.yaml"`
	OutputFile string   `json:"outputFile,omitempty" yaml:"outputFile,omitempty" doc:"Written output file path when --output-file is set" maxLength:"1024" example:"./my-solution.yaml"`
	Features   []string `json:"features" yaml:"features" doc:"Included scaffold features" maxItems:"16"`
	NextSteps  []string `json:"nextSteps" yaml:"nextSteps" doc:"Recommended next steps" maxItems:"16"`
	YAML       string   `json:"yaml" yaml:"yaml" doc:"Generated solution YAML content" maxLength:"1048576" example:"apiVersion: scafctl.io/v1"`
}

// SolutionOptions holds options for the new solution command.
type SolutionOptions struct {
	IOStreams      *terminal.IOStreams
	CliParams      *settings.Run
	Name           string
	PositionalName string
	Description    string
	Version        string
	Features       string
	Providers      string
	FromExample    string
	FromExampleSet bool
	OutputFile     string
	flags.KvxOutputFlags
}

func (o *SolutionOptions) invocationPrefix(ctx context.Context) string {
	bin := settings.CliBinaryName
	var cmdPrefix []string
	if o.CliParams != nil {
		if o.CliParams.BinaryName != "" {
			bin = o.CliParams.BinaryName
		}
		cmdPrefix = o.CliParams.CommandPrefix
	}
	if len(cmdPrefix) == 0 {
		cmdPrefix = settings.CommandPrefixFromContext(ctx)
	}
	return settings.InvocationPrefix(bin, cmdPrefix)
}

func (o *SolutionOptions) kvxOptions(ctx context.Context) *kvx.OutputOptions {
	binaryName := settings.CliBinaryName
	if o.CliParams != nil && o.CliParams.BinaryName != "" {
		binaryName = o.CliParams.BinaryName
	}
	appName := o.AppName
	if appName == "" {
		appName = binaryName + " new solution"
	}
	noColor := o.CliParams != nil && o.CliParams.NoColor
	return flags.ToKvxOutputOptions(&o.KvxOutputFlags,
		kvx.WithIOStreams(o.IOStreams),
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithOutputColumnHints(map[string]tui.ColumnHint{
			"yaml":      {Hidden: true},
			"nextSteps": {Hidden: true},
		}),
	)
}

// CommandSolution creates the 'new solution' command.
func CommandSolution(cliParams *settings.Run, ioStreams *terminal.IOStreams, _ string) *cobra.Command {
	opts := &SolutionOptions{}

	binaryName := settings.CliBinaryName
	var cmdPrefix []string
	if cliParams != nil {
		if cliParams.BinaryName != "" {
			binaryName = cliParams.BinaryName
		}
		cmdPrefix = cliParams.CommandPrefix
	}
	invPrefix := settings.InvocationPrefix(binaryName, cmdPrefix)

	cCmd := &cobra.Command{
		Use:     "solution [name]",
		Aliases: []string{"sol", "s", "solutions"},
		Short:   "Create a new solution scaffold",
		Long: cmdutil.ReplaceBinaryName(heredoc.Doc(`
			Generate a new solution YAML scaffold with best practices.

			Creates a well-structured solution file with the specified features
			and provider examples. Output defaults to stdout so you can pipe
			it to a file or review before saving.

			Available features:
			  parameters   - Input parameters with validation
			  resolvers    - Data resolution from providers
			  actions      - Workflow actions
			  transforms   - Data transformation
			  validation   - Input validation rules
			  tests        - Test suite scaffold
			  composition  - Solution composition

			Examples:
			  # Launch interactive scaffold wizard with live YAML preview (Alt+D)
			  scafctl new solution -i

			  # Create a basic solution using a positional name
			  scafctl new solution my-deploy -d "Deploy to Kubernetes"

			  # Create a basic solution using --name
			  scafctl new solution -n my-deploy -d "Deploy to Kubernetes"

			  # Include specific features
			  scafctl new solution my-deploy -d "Deploy to K8s" \
			    --features parameters,resolvers,actions

			  # Include provider-specific examples
			  scafctl new solution my-deploy -d "Deploy" \
			    --providers exec,http

			  # Bootstrap from a curated built-in starter example
			  scafctl new solution --from-example render-config --output-file render-config.yaml
			  scafctl new solution my-config --from-example render-config -d "Custom config"

			  # Write to a file
			  scafctl new solution my-deploy -d "Deploy" --output-file my-deploy.yaml

			  # Pipe to file
			  scafctl new solution my-deploy -d "Deploy" > my-deploy.yaml
		`), invPrefix),
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			ctx := settings.IntoContext(cmd.Context(), cliParams)

			if lgr := logger.FromContext(cmd.Context()); lgr != nil {
				ctx = logger.WithLogger(ctx, lgr)
			}

			w := writer.FromContext(cmd.Context())
			if w == nil {
				w = writer.New(ioStreams, cliParams)
			}
			ctx = writer.WithWriter(ctx, w)

			opts.IOStreams = ioStreams
			opts.CliParams = cliParams
			opts.FormatExplicit = cmd.Flags().Changed("output")
			opts.FromExampleSet = cmd.Flags().Changed("from-example")
			opts.AppName = binaryName + " new solution"
			opts.PositionalName = ""
			if len(args) > 0 {
				opts.PositionalName = args[0]
			}

			return opts.Run(ctx)
		},
		SilenceUsage: true,
	}

	cCmd.Flags().StringVarP(&opts.Name, "name", "n", "", "Solution name (lowercase, hyphens, 3-60 chars)")
	cCmd.Flags().StringVarP(&opts.Description, "description", "d", "", "Brief description of the solution (required unless using -i or --from-example)")
	cCmd.Flags().StringVar(&opts.Version, "version", "", "Semantic version (optional, for catalog publishing)")
	cCmd.Flags().StringVar(&opts.Features, "features", "", "Comma-separated features: parameters,resolvers,actions,transforms,validation,tests,composition")
	cCmd.Flags().StringVar(&opts.Providers, "providers", "", "Comma-separated provider examples to include")
	cCmd.Flags().StringVar(&opts.FromExample, "from-example", "", fmt.Sprintf("Bootstrap from an embedded example by name, slug, or path (see '%s get examples')", invPrefix))
	cCmd.Flags().StringVar(&opts.OutputFile, "output-file", "", "Output file path (default: stdout)")
	flags.AddKvxOutputFlagsToStruct(cCmd, &opts.KvxOutputFlags)

	return cCmd
}

// Run executes the new solution command.
func (o *SolutionOptions) Run(ctx context.Context) error {
	w := writer.FromContext(ctx)
	if w == nil {
		return fmt.Errorf("writer not initialized in context")
	}

	if err := flags.ValidateKvxOutputFormat(o.Output); err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if name, posName := strings.TrimSpace(o.Name), strings.TrimSpace(o.PositionalName); name != "" && posName != "" && name != posName {
		err := fmt.Errorf("conflicting solution names: positional argument %q does not match --name %q", posName, name)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	if o.FromExampleSet || strings.TrimSpace(o.FromExample) != "" {
		return o.runFromExample(ctx, w)
	}

	if o.Interactive {
		if err := o.runInteractiveWizard(ctx); err != nil {
			return err
		}
	}

	if strings.TrimSpace(o.Description) == "" {
		err := fmt.Errorf("required flag \"description\" not set (pass -d/--description or use -i/--interactive)")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	name := strings.TrimSpace(o.Name)
	posName := strings.TrimSpace(o.PositionalName)
	switch {
	case name == "" && posName == "":
		err := fmt.Errorf("solution name is required: pass <name> positionally or via --name (-n)")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	case name != "" && posName != "" && name != posName:
		err := fmt.Errorf("conflicting solution names: positional argument %q does not match --name %q", posName, name)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	case name == "":
		name = posName
	}

	// Build features map
	features := make(map[string]bool)
	if o.Features != "" {
		for _, f := range strings.Split(o.Features, ",") {
			f = strings.TrimSpace(f)
			if f != "" {
				// Validate feature name
				valid := false
				for _, vf := range scaffold.ValidFeatures {
					if f == vf {
						valid = true
						break
					}
				}
				if !valid {
					err := fmt.Errorf("unknown feature %q; valid features: %s", f, strings.Join(scaffold.ValidFeatures, ", "))
					w.Errorf("%v", err)
					return exitcode.WithCode(err, exitcode.InvalidInput)
				}
				features[f] = true
			}
		}
	}

	// Parse providers
	var providers []string
	if o.Providers != "" {
		for _, p := range strings.Split(o.Providers, ",") {
			p = strings.TrimSpace(p)
			if p != "" {
				providers = append(providers, p)
			}
		}
	}

	// Build scaffold
	result := scaffold.Solution(scaffold.Options{
		Name:        name,
		Description: o.Description,
		Version:     o.Version,
		Features:    features,
		Providers:   providers,
	})

	return o.emitResult(ctx, w, result)
}

func (o *SolutionOptions) runFromExample(ctx context.Context, w *writer.Writer) error {
	if o.Interactive {
		err := fmt.Errorf("--from-example cannot be combined with -i/--interactive")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if strings.TrimSpace(o.Features) != "" {
		err := fmt.Errorf("--from-example cannot be combined with --features")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}
	if strings.TrimSpace(o.Providers) != "" {
		err := fmt.Errorf("--from-example cannot be combined with --providers")
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	name := strings.TrimSpace(o.Name)
	if name == "" {
		name = strings.TrimSpace(o.PositionalName)
	}

	invPrefix := o.invocationPrefix(ctx)
	result, err := scaffold.FromExample(scaffold.FromExampleOptions{
		Example:     o.FromExample,
		Name:        name,
		Description: o.Description,
		Version:     o.Version,
		OutputFile:  strings.TrimSpace(o.OutputFile),
		BinaryName:  invPrefix,
	})
	if err != nil {
		switch {
		case errors.Is(err, examples.ErrExampleNotFound):
			w.Errorf("Example not found: %s", o.FromExample)
			w.PlainStderrf("Run '%s get examples' to list available examples.", invPrefix)
			return exitcode.WithCode(err, exitcode.FileNotFound)
		case errors.Is(err, scaffold.ErrMultiFileExample):
			w.Errorf("%v", err)
			w.PlainStderrf("Run '%s get examples %s' to inspect the entry YAML, or copy the example directory with its companion files.", invPrefix, o.FromExample)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		case errors.Is(err, examples.ErrAmbiguousExample),
			errors.Is(err, examples.ErrPathTraversal),
			errors.Is(err, scaffold.ErrNotSolutionExample):
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.InvalidInput)
		default:
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
	}

	return o.emitResult(ctx, w, result)
}

func (o *SolutionOptions) emitResult(ctx context.Context, w *writer.Writer, result *scaffold.Result) error {
	kvxOpts := o.kvxOptions(ctx)
	shouldKvx := cmdutil.ShouldUseKvx(kvxOpts)

	// Write output file when requested regardless of display format.
	if o.OutputFile != "" {
		if err := os.WriteFile(o.OutputFile, []byte(result.YAML), 0o600); err != nil {
			w.Errorf("failed to write file: %v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		if !shouldKvx {
			w.Successf("Solution written to %s\n", o.OutputFile)
			if len(result.NextSteps) > 0 {
				w.Plain("")
				w.Infof("Next steps:")
				for _, step := range result.NextSteps {
					w.Plainf("  • %s\n", step)
				}
			}
			return nil
		}
	}

	if shouldKvx {
		out := SolutionScaffoldOutput{
			Name:       result.Name,
			Filename:   result.Filename,
			OutputFile: o.OutputFile,
			Features:   result.Features,
			NextSteps:  result.NextSteps,
			YAML:       result.YAML,
		}
		if err := cmdutil.WriteKvxResult(kvxOpts, out); err != nil {
			w.Errorf("%v", err)
			return exitcode.WithCode(err, exitcode.GeneralError)
		}
		return nil
	}

	// Default -o auto without --output-file: emit raw generated solution YAML to stdout.
	w.Plain(result.YAML)

	return nil
}

func (o *SolutionOptions) runInteractiveWizard(ctx context.Context) error {
	w := writer.FromContext(ctx)
	parsedFmt, _ := kvx.ParseOutputFormat(o.Output)
	gate := kvx.PromptGateOptions{
		IOStreams:    o.IOStreams,
		CliParams:    o.CliParams,
		OutputFormat: parsedFmt,
	}
	if err := kvx.CheckPromptGate(ctx, gate); err != nil {
		err = fmt.Errorf("-i/--interactive requires an interactive terminal: %w", err)
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	binaryName := settings.CliBinaryName
	if o.CliParams != nil && o.CliParams.BinaryName != "" {
		binaryName = o.CliParams.BinaryName
	}

	schemaJSON, err := scaffold.SolutionFormSchema(binaryName)
	if err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	initialValues := make(map[string]any)
	initialName := strings.TrimSpace(o.Name)
	if initialName == "" {
		initialName = strings.TrimSpace(o.PositionalName)
	}
	if initialName != "" {
		initialValues["name"] = initialName
	}
	if strings.TrimSpace(o.Description) != "" {
		initialValues["description"] = strings.TrimSpace(o.Description)
	}
	if strings.TrimSpace(o.Version) != "" {
		initialValues["version"] = strings.TrimSpace(o.Version)
	}
	if strings.TrimSpace(o.Features) != "" {
		var featList []string
		for _, f := range strings.Split(o.Features, ",") {
			if trimmed := strings.TrimSpace(f); trimmed != "" {
				featList = append(featList, trimmed)
			}
		}
		if len(featList) > 0 {
			initialValues["features"] = featList
		}
	}
	if strings.TrimSpace(o.Providers) != "" {
		var provList []string
		for _, p := range strings.Split(o.Providers, ",") {
			if trimmed := strings.TrimSpace(p); trimmed != "" {
				provList = append(provList, trimmed)
			}
		}
		if len(provList) > 0 {
			initialValues["providers"] = provList
		}
	}
	if strings.TrimSpace(o.OutputFile) != "" {
		initialValues["output-file"] = strings.TrimSpace(o.OutputFile)
	}

	res, err := kvx.RunPromptForm(ctx, kvx.FormRunOptions{
		Gate:          gate,
		AppName:       binaryName + " new solution",
		InitialValues: initialValues,
		SchemaJSON:    schemaJSON,
		NoColor:       o.CliParams != nil && o.CliParams.NoColor,
		OnFormPreview: func(values map[string]any) (any, error) {
			return scaffold.PreviewFromFormValues(values), nil
		},
		OnFormSubmit: func(formRes tui.FormResult) error {
			return scaffold.ValidateFormValues(formRes.Values)
		},
	})
	if err != nil {
		if errors.Is(err, kvx.ErrCancelled) {
			w.Info("Cancelled.")
			return exitcode.WithCode(err, exitcode.Interrupted)
		}
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	if res == nil || !res.Submitted {
		w.Info("Cancelled.")
		return exitcode.WithCode(kvx.ErrCancelled, exitcode.Interrupted)
	}

	if err := scaffold.ValidateFormValues(res.Values); err != nil {
		w.Errorf("%v", err)
		return exitcode.WithCode(err, exitcode.InvalidInput)
	}

	opts, outputFile := scaffold.OptionsFromFormValues(res.Values)
	o.Name = opts.Name
	o.PositionalName = ""
	o.Description = opts.Description
	o.Version = opts.Version
	if len(opts.Features) > 0 {
		o.Features = strings.Join(scaffold.FeatureKeys(opts.Features), ",")
	} else {
		o.Features = ""
	}
	if len(opts.Providers) > 0 {
		o.Providers = strings.Join(opts.Providers, ",")
	} else {
		o.Providers = ""
	}
	o.OutputFile = outputFile
	// Disable kvx output TUI after the wizard completes so the generated YAML
	// is written directly to stdout or --output-file.
	o.Interactive = false
	return nil
}
