// Copyright 2025-2026 Oakwood Commons
// SPDX-License-Identifier: Apache-2.0

package commands

import (
	"context"
	_ "embed"
	"fmt"
	"io"
	"strings"

	"github.com/MakeNowJust/heredoc/v2"
	"github.com/oakwood-commons/kvx/pkg/tui"
	"github.com/oakwood-commons/scafctl/pkg/cmd/flags"
	"github.com/oakwood-commons/scafctl/pkg/cmdinfo"
	"github.com/oakwood-commons/scafctl/pkg/exitcode"
	"github.com/oakwood-commons/scafctl/pkg/settings"
	"github.com/oakwood-commons/scafctl/pkg/terminal"
	"github.com/oakwood-commons/scafctl/pkg/terminal/kvx"
	"github.com/oakwood-commons/scafctl/pkg/terminal/writer"
	"github.com/spf13/cobra"
)

//go:embed commands_schema.json
var commandsSchemaJSON []byte

// CommandSummary is the table-friendly output for command listing.
type CommandSummary struct {
	Name      string `json:"name" yaml:"name" required:"true"`
	Short     string `json:"short" yaml:"short"`
	Group     string `json:"group" yaml:"group"`
	Aliases   string `json:"aliases" yaml:"aliases"`
	FlagCount int    `json:"flagCount" yaml:"flagCount"`
}

// Options holds options for the get commands and explore commands.
type Options struct {
	IOStreams  *terminal.IOStreams
	CliParams  *settings.Run
	BinaryName string
	LeafOnly   bool

	// kvx output integration
	flags.KvxOutputFlags
}

// CommandCommands creates the 'get command' subcommand.
func CommandCommands(cliParams *settings.Run, ioStreams *terminal.IOStreams, binaryName string) *cobra.Command {
	opts := &Options{}
	binaryName = resolveBinaryName(cliParams, binaryName)

	cmd := &cobra.Command{
		Use:     "command [path...]",
		Aliases: []string{"commands", "cmd", "cmds"},
		Short:   "List all available commands with structured output",
		Long: heredoc.Doc(`
			List all available CLI commands with full kvx output support.

			By default, lists all commands (parent and leaf). Use --leaf to
			show only actionable commands (those without subcommands).

			Supports all kvx output formats including interactive TUI mode (-i)
			for searchable command discovery with split preview and an x-kvx-form
			flag builder. Pass an optional command path (e.g. 'run solution') to
			inspect or interactively build flags for that specific command.
		`),
		Example: heredoc.Docf(`
			# List all commands as a table
			$ %[1]s get command

			# List only leaf (actionable) commands
			$ %[1]s get command --leaf

			# Interactive command explorer with split preview and flag builder
			$ %[1]s get command -i

			# Open the interactive flag builder directly for a command
			$ %[1]s get command run solution -i

			# JSON output for scripting
			$ %[1]s get command -o json

			# Filter commands by group
			$ %[1]s get command -o json -w '_.group == "core"'

			# Tree view of command hierarchy
			$ %[1]s get command -o tree
		`, binaryName),
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.IOStreams = ioStreams
			opts.CliParams = cliParams
			opts.AppName = binaryName
			opts.BinaryName = binaryName
			return runCommands(cmd, args, opts, binaryName+" get command")
		},
		SilenceUsage: true,
	}

	cmd.Flags().BoolVar(&opts.LeafOnly, "leaf", false, "Show only leaf commands (actionable, no subcommands)")
	flags.AddKvxOutputFlagsToStruct(cmd, &opts.KvxOutputFlags)

	return cmd
}

func resolveBinaryName(cliParams *settings.Run, binaryName string) string {
	if binaryName != "" {
		return binaryName
	}
	if cliParams != nil && cliParams.BinaryName != "" {
		return cliParams.BinaryName
	}
	return settings.CliBinaryName
}

func runCommands(cmd *cobra.Command, args []string, opts *Options, appName string) error {
	ctx := cmd.Context()
	if ctx == nil {
		ctx = context.Background()
	}
	w := writer.FromContext(ctx)
	if w == nil && opts.IOStreams != nil {
		w = writer.New(opts.IOStreams, opts.CliParams)
		ctx = writer.WithWriter(ctx, w)
	}

	root := cmd.Root()
	noColor := opts.CliParams != nil && opts.CliParams.NoColor

	// Direct command path lookup (e.g. "get command run solution -i" or "explore run solution").
	if len(args) > 0 {
		targetPath := strings.Join(args, " ")
		targetCmd := findCommandForExplorer(cmd, targetPath)
		if targetCmd == nil {
			err := fmt.Errorf("command %q not found", targetPath)
			if w != nil {
				w.Errorf("%v", err)
			}
			return exitcode.WithCode(err, exitcode.FileNotFound)
		}

		if flags.ShouldLaunchInteractiveForm(&opts.KvxOutputFlags) {
			return runInteractiveCommandForm(ctx, w, opts, targetCmd, appName)
		}

		detail := cmdinfo.GetCommandDetail(targetCmd)
		kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags,
			kvx.WithOutputContext(ctx),
			kvx.WithOutputNoColor(noColor),
			kvx.WithOutputAppName(appName),
			kvx.WithIOStreams(opts.IOStreams),
		)
		return kvxOpts.Write(detail)
	}

	var submitted *kvx.FormResult
	extraOpts := []kvx.OutputOption{
		kvx.WithOutputContext(ctx),
		kvx.WithOutputNoColor(noColor),
		kvx.WithOutputAppName(appName),
		kvx.WithIOStreams(opts.IOStreams),
		kvx.WithOutputDisplaySchemaJSON(commandsSchemaJSON),
		kvx.WithOutputColumnOrder([]string{"name", "short"}),
		kvx.WithOutputColumnHints(map[string]tui.ColumnHint{
			"name":        {DisplayName: "Name", MaxWidth: 48, Priority: 20, Required: true},
			"short":       {DisplayName: "Description", MaxWidth: 36, Priority: 10, Flex: true},
			"group":       {Hidden: true},
			"aliases":     {Hidden: true},
			"flagCount":   {Hidden: true},
			"deprecated":  {Hidden: true},
			"hasChildren": {Hidden: true},
			"usage":       {Hidden: true},
			"examples":    {Hidden: true},
			"formSchema":  {Hidden: true},
		}),
	}
	if opts.Interactive {
		extraOpts = append(extraOpts, kvx.WithOutputOnFormSubmit(func(res kvx.FormResult) error {
			cp := res
			submitted = &cp
			return nil
		}))
	}

	kvxOpts := flags.ToKvxOutputOptions(&opts.KvxOutputFlags, extraOpts...)

	// Interactive command explorer: attach per-command x-kvx-form schemas so users
	// can browse with split preview and open the flag builder for any selected command.
	if opts.Interactive && kvxOpts.Expression == "" && (!opts.FormatExplicit || kvxOpts.Format == kvx.OutputFormatAuto) {
		interactiveCmds := cmdinfo.CollectInteractiveCommands(root, opts.LeafOnly)
		if kvxOpts.Where != "" {
			filtered, err := kvx.FilterSliceWhere(kvxOpts.Where, interactiveCmds, func(c cmdinfo.InteractiveCommandInfo) any {
				return commandFilterMap(c.CommandInfo)
			})
			if err != nil {
				return err
			}
			interactiveCmds = filtered
			kvxOpts.Where = ""
		}
		if err := kvxOpts.Write(interactiveCmds); err != nil {
			return err
		}
		if submitted != nil && submitted.Submitted && w != nil {
			outCmd := submitted.Command
			if submitted.Target != "" {
				if targetCmd := findCommandForExplorer(cmd, submitted.Target); targetCmd != nil {
					if formatted := cmdinfo.FormatCommandFromFormValues(targetCmd, submitted.Values); formatted != "" {
						outCmd = formatted
					}
				}
			}
			if outCmd != "" {
				w.Plainln(outCmd)
			}
		}
		return nil
	}

	commands := cmdinfo.CollectCommands(root, opts.LeafOnly)

	if kvxOpts.Where != "" {
		filtered, err := kvx.FilterSliceWhere(kvxOpts.Where, commands, commandFilterMap)
		if err != nil {
			return err
		}
		commands = filtered
		kvxOpts.Where = ""
	}

	if kvxOpts.Expression != "" && !kvx.IsStructuredFormat(kvxOpts.Format) {
		maps := make([]any, len(commands))
		for i, c := range commands {
			maps[i] = commandFilterMap(c)
		}
		return kvxOpts.Write(maps)
	}

	// Full data for structured formats, diagram formats, expression, and interactive TUI; flat summary for table/list/text
	if kvx.IsStructuredFormat(kvxOpts.Format) || kvx.IsDiagramFormat(kvxOpts.Format) || opts.Interactive || opts.Expression != "" {
		return kvxOpts.Write(commands)
	}

	summaries := make([]CommandSummary, 0, len(commands))
	for _, c := range commands {
		summaries = append(summaries, CommandSummary{
			Name:      c.Name,
			Short:     c.Short,
			Group:     c.Group,
			Aliases:   strings.Join(c.Aliases, ", "),
			FlagCount: c.FlagCount,
		})
	}
	return kvxOpts.Write(summaries)
}

// findCommandForExplorer resolves targetPath starting from cmd.Root(), falling
// back to ancestor command roots (supporting embedders that mount scafctl as a
// subcommand tree) and skipping hidden internal commands such as __complete.
func findCommandForExplorer(cmd *cobra.Command, targetPath string) *cobra.Command {
	candidates := []*cobra.Command{cmd.Root()}
	if p := cmd.Parent(); p != nil {
		candidates = append(candidates, p)
		if gp := p.Parent(); gp != nil {
			candidates = append(candidates, gp)
		}
	}
	for _, root := range candidates {
		if root == nil {
			continue
		}
		if found := cmdinfo.FindCommand(root, targetPath); found != nil && !found.Hidden {
			return found
		}
	}
	return nil
}

func runInteractiveCommandForm(ctx context.Context, w *writer.Writer, opts *Options, targetCmd *cobra.Command, appName string) error {
	schemaJSON, err := cmdinfo.BuildCommandFormSchemaJSON(targetCmd)
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}

	_, parsedDS, _ := tui.ParseSchemaWithDisplay(schemaJSON)
	var formCfg *kvx.FormDisplayConfig
	if parsedDS != nil {
		formCfg = parsedDS.Form
	}

	// Precompute command metadata and flag formatter under cmdinfo's mutex so
	// OnFormPreview never invokes lazy-mutating Cobra methods concurrently from
	// the TUI event loop.
	detail := cmdinfo.GetCommandDetail(targetCmd)
	formatter := cmdinfo.BuildCommandFormFormatter(targetCmd)
	previewFn := buildCommandPreviewFunc(detail, formCfg, formatter)

	var inReader io.Reader
	outWriter := io.Discard
	if opts.IOStreams != nil {
		inReader = opts.IOStreams.In
		if opts.IOStreams.Out != nil {
			outWriter = opts.IOStreams.Out
		}
	}

	noColor := opts.CliParams != nil && opts.CliParams.NoColor
	res, err := kvx.RunForm(nil, schemaJSON,
		kvx.WithContext(ctx),
		kvx.WithWriter(w),
		kvx.WithIO(inReader, outWriter),
		kvx.WithNoColor(noColor),
		kvx.WithAppName(appName),
		kvx.WithOnFormPreview(previewFn),
	)
	if err != nil {
		if w != nil {
			w.Errorf("%v", err)
		}
		return exitcode.WithCode(err, exitcode.GeneralError)
	}
	if res != nil && res.Submitted && w != nil {
		outCmd := res.Command
		if formatter != nil {
			if formatted := formatter.FormatCommand(res.Values); formatted != "" {
				outCmd = formatted
			}
		}
		if outCmd != "" {
			w.Plainln(outCmd)
		}
	}
	return nil
}

func buildCommandPreviewFunc(detail cmdinfo.CommandDetail, formCfg *kvx.FormDisplayConfig, formatter *cmdinfo.CommandFormFormatter) kvx.FormPreviewFunc {
	return func(values map[string]any) (any, error) {
		safeFlags := values
		if formCfg != nil {
			safeFlags = kvx.RedactFormSecrets(formCfg, values)
		}
		payload := map[string]any{
			"command": detail.Name,
			"usage":   detail.Usage,
			"flags":   safeFlags,
		}
		if formatter != nil {
			if formatted := formatter.FormatCommand(values); formatted != "" {
				payload["invocation"] = formatted
			}
		}
		return payload, nil
	}
}

func commandFilterMap(c cmdinfo.CommandInfo) any {
	aliases := c.Aliases
	if aliases == nil {
		aliases = []string{}
	}
	return map[string]any{
		"name":        c.Name,
		"short":       c.Short,
		"group":       c.Group,
		"aliases":     aliases,
		"deprecated":  c.Deprecated,
		"hasChildren": c.HasChildren,
		"flagCount":   c.FlagCount,
	}
}
